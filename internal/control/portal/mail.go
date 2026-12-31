package portal

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"sync"
	"time"

	"claudam/internal/control/mailer"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Mailer hands one mail to the operator's SMTP server. The portal never
// sees the account it goes through (12 §2.2). A failure of the server is a
// *mailer.Error, no account at all mailer.ErrNotConfigured.
type Mailer interface {
	Send(ctx context.Context, m mailer.Mail) error
}

// Mails with a link or a code wait in memory: they are worth nothing after
// a restart, and must not be written down (12 §3.2). Notifications wait in
// mail_outbox.
var letterRetries = []time.Duration{10 * time.Second, time.Minute}

const (
	// noticeLife is when a notification is given up.
	noticeLife = 24 * time.Hour
	// deliverEvery bounds how long a notification waits to be looked at.
	deliverEvery = time.Minute
)

// noticeRetry is how long after the nth failure a notification is tried
// again.
func noticeRetry(failures int) time.Duration {
	steps := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}
	if failures <= len(steps) {
		return steps[max(failures, 1)-1]
	}
	return 2 * time.Hour
}

// letter is a mail with a link or a code in it.
type letter struct {
	mail  mailer.Mail
	tries int
	next  time.Duration
	// until is when what is in it stops working; it is not sent after.
	until time.Duration
}

type letters struct {
	mu   sync.Mutex
	q    []*letter
	wake chan struct{}
}

func newLetters() *letters { return &letters{wake: make(chan struct{}, 1)} }

func (l *letters) add(x *letter) {
	l.mu.Lock()
	l.q = append(l.q, x)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// due takes the letter that waits the longest out of the queue, and drops
// the ones that are too late.
func (l *letters) due(mono time.Duration) *letter {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found *letter
	keep := l.q[:0]
	for _, x := range l.q {
		switch {
		case mono >= x.until:
		case found == nil && mono >= x.next:
			found = x
		default:
			keep = append(keep, x)
		}
	}
	clear(l.q[len(keep):])
	l.q = keep
	return found
}

// wait is how long until a letter is due, at most deliverEvery.
func (l *letters) wait(mono time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	d := deliverEvery
	for _, x := range l.q {
		d = min(d, max(x.next-mono, 0))
	}
	return d
}

// Run sends mails until ctx ends.
func (s *Server) Run(ctx context.Context) {
	for {
		t := time.NewTimer(s.deliver(ctx))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.letters.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// deliver sends everything that is due, letters before notifications, and
// returns how long to wait before looking again.
func (s *Server) deliver(ctx context.Context) time.Duration {
	if n, err := s.DB.PruneNotices(ctx, s.Now().Add(-noticeLife)); err != nil {
		if ctx.Err() == nil {
			s.Log.Error("notifications to users: giving up old ones failed", "err", err)
		}
	} else if n > 0 {
		s.Log.Warn("notifications to users given up after a day", "count", n)
	}
	for ctx.Err() == nil {
		if x := s.letters.due(s.Mono()); x != nil {
			s.sendLetter(ctx, x)
			continue
		}
		if !s.sendNotice(ctx) {
			break
		}
	}
	return s.letters.wait(s.Mono())
}

func (s *Server) sendLetter(ctx context.Context, x *letter) {
	err := s.send(ctx, x.mail)
	if err == nil || ctx.Err() != nil || errors.Is(err, mailer.ErrNotConfigured) || x.tries >= len(letterRetries) {
		return
	}
	x.next = s.Mono() + letterRetries[x.tries]
	x.tries++
	s.letters.add(x)
}

// sendNotice sends the notification that is due the longest and reports
// whether there may be another.
func (s *Server) sendNotice(ctx context.Context) bool {
	fail := func(err error) bool {
		if ctx.Err() == nil {
			s.Log.Error("notifications to users: reading or writing the queue failed", "err", err)
		}
		return false
	}
	st, err := s.DB.PortalState(ctx)
	if err != nil {
		return fail(err)
	}
	if !st.Mail {
		return false
	}
	n, err := s.DB.NextNotice(ctx, s.Now())
	if errors.Is(err, pg.ErrNotFound) {
		return false
	}
	if err != nil {
		return fail(err)
	}
	drop := func() bool {
		// The mail is out: forget it even if the process is stopping.
		if err := s.DB.DropNotice(context.WithoutCancel(ctx), n.ID); err != nil {
			return fail(err)
		}
		return true
	}
	if n.Disabled {
		return drop()
	}
	m, err := s.noticeMail(ctx, n)
	if errors.Is(err, pg.ErrNotFound) {
		return drop()
	}
	if errors.Is(err, errUnknownNotice) {
		s.Log.Error("a notification to a user cannot be written", "kind", n.Kind, "id", n.ID, "err", err)
		return drop()
	}
	if err != nil {
		return fail(err)
	}
	switch err := s.send(ctx, m); {
	case err == nil:
		return drop()
	case ctx.Err() != nil || errors.Is(err, mailer.ErrNotConfigured):
		return false
	}
	if err := s.DB.DeferNotice(ctx, n.ID, s.Now().Add(noticeRetry(n.Attempts+1))); err != nil {
		return fail(err)
	}
	return true
}

// send sends one mail and records the first failure of a row of them
// (12 §4), with fixed words only. Only deliver calls it.
func (s *Server) send(ctx context.Context, m mailer.Mail) error {
	if s.Mail == nil {
		return mailer.ErrNotConfigured
	}
	err := s.Mail.Send(ctx, m)
	if err == nil {
		s.mailFailing = false
		return nil
	}
	if ctx.Err() != nil || errors.Is(err, mailer.ErrNotConfigured) {
		return err
	}
	details := map[string]any{"class": "Internal"}
	var failed *mailer.Error
	if errors.As(err, &failed) {
		details["class"] = failed.Class
		if failed.Code != 0 {
			details["code"] = failed.Code
		}
		s.Log.Warn("a mail to a user was not sent", "class", failed.Class, "code", failed.Code)
	} else {
		s.Log.Error("a mail to a user was not sent", "err", err)
	}
	if !s.mailFailing {
		s.mailFailing = true
		s.event(ctx, resources.EvCPMailFailed, "a mail to a user was not sent", details)
	}
	return err
}

func (s *Server) event(ctx context.Context, code, message string, details map[string]any) {
	if err := s.DB.AddEvent(context.WithoutCancel(ctx), nil, resources.EventLevels[code], code, "", "", message, details); err != nil {
		s.Log.Error("event not recorded", "code", code, "err", err)
	}
}

// ---------- what the mails say ----------

const mailFooter = "\n这封邮件由系统自动发出，回复没有人看。\n"

func (s *Server) registerMail(to, token string) mailer.Mail {
	return mailer.Mail{To: to, Subject: "设置密码，完成注册", Text: "有人用这个邮箱在 " + s.Origin + " 注册账号。\n\n" +
		"是你的话，30 分钟内打开下面的链接设置密码，账号就建好了。链接只能用一次。\n\n" +
		s.Origin + "/register/complete#" + token + "\n\n" +
		"不是你的话不用理会：不打开链接就不会建账号。\n" + mailFooter}
}

func (s *Server) hasAccountMail(to string) mailer.Mail {
	return mailer.Mail{To: to, Subject: "这个邮箱已经有账号", Text: "有人用这个邮箱在 " + s.Origin + " 注册，但它已经有账号了。\n\n" +
		"是你的话，直接登录就行：\n\n" + s.Origin + "/login\n\n" +
		"忘了密码，或者一直用 Google 登录、没设过密码，用「忘了密码」设一个：\n\n" + s.Origin + "/forgot\n\n" +
		"不是你的话不用理会，你的账号没有任何变化。\n" + mailFooter}
}

func (s *Server) resetMail(to, token string) mailer.Mail {
	return mailer.Mail{To: to, Subject: "设置新密码", Text: "有人要给你在 " + s.Origin + " 的账号设置新密码。\n\n" +
		"是你的话，30 分钟内打开下面的链接。链接只能用一次。设好之后，所有设备都要重新登录。\n\n" +
		s.Origin + "/reset#" + token + "\n\n" +
		"不是你的话不用理会，密码不会变。\n" + mailFooter}
}

func (s *Server) noAccountMail(to string) mailer.Mail {
	return mailer.Mail{To: to, Subject: "这个邮箱没有账号", Text: "有人用这个邮箱在 " + s.Origin + " 找回密码，但它没有注册过账号。\n\n" +
		"是你的话，看看注册时用的是不是别的邮箱。不是你的话不用理会。\n" + mailFooter}
}

func (s *Server) disabledMail(to string) mailer.Mail {
	return mailer.Mail{To: to, Subject: "你的账号已停用", Text: "有人用这个邮箱在 " + s.Origin + " 找回密码。这个账号已经停用，现在不能登录，也不能设新密码。\n\n" +
		"有疑问请联系管理员。\n" + mailFooter}
}

func (s *Server) codeMail(to, code string) mailer.Mail {
	return mailer.Mail{To: to, Subject: "验证码 " + code, Text: "你在 " + s.Origin + " 的验证码：\n\n    " + code + "\n\n" +
		"10 分钟内有效。不要告诉任何人，我们不会来问你要。\n\n" +
		"没有在要验证码的话，可能有人登录着你的账号：请到账号页查看登录中的设备。\n" + mailFooter}
}

var errUnknownNotice = errors.New("unknown kind of notification")

// noticeMail writes the mail of a notification. pg.ErrNotFound: there is
// nothing to say any more.
func (s *Server) noticeMail(ctx context.Context, n pg.Notice) (mailer.Mail, error) {
	var d pg.NoticeData
	if json.Unmarshal(n.Data, &d) != nil {
		return mailer.Mail{}, errUnknownNotice
	}
	m := mailer.Mail{To: n.Email}
	home := "\n" + s.Origin + "/\n"
	switch n.Kind {
	case "RequestsClosed":
		m.Subject = "工作环境已改为直接购买"
		m.Text = "原申请已关闭，不会扣款。登录后可以选择产品购买。" + home
	case "PaymentReceived":
		m.Subject = "付款成功"
		m.Text = "已收到订单 " + d.Order + " 的付款。无需重复支付，请登录查看进度。" + home
	case "Renewed", "TermSuspended", "RetentionExtended", "RetentionEnding", "DeletionScheduled", "ExpiresSoon", "ExpiresTomorrow":
		var end, until time.Time
		var state string
		var version int64
		var stopped bool
		var deletion *time.Time
		err := s.DB.Pool.QueryRow(ctx, `SELECT d.expires_at,d.retain_until,d.state,d.version,coalesce(d.previous_power='Stopped',false),t.delete_after FROM tenant_terms d JOIN tenants t ON t.id=d.tenant_id
 WHERE d.tenant_id=$1 AND t.owner_user_id=$2 AND t.owner_version=d.owner_version`, d.Environment, n.UserID).Scan(&end, &until, &state, &version, &stopped, &deletion)
		if errors.Is(err, pgx.ErrNoRows) {
			return m, pg.ErrNotFound
		}
		if err != nil {
			return m, err
		}
		if d.Version != 0 && version != d.Version {
			return m, pg.ErrNotFound
		}
		if n.Kind == "DeletionScheduled" {
			if state != "Ending" || deletion == nil || !s.Now().Before(*deletion) {
				return m, pg.ErrNotFound
			}
			help := "联系我们"
			if s.Contact != "" {
				help = "写邮件到 " + s.Contact
			}
			m.Subject = "环境即将销毁"
			m.Text = "环境 " + d.Environment + " 的续费期已过，最早在 " + deletion.UTC().Format(time.RFC3339) + " 开始销毁，之后数据无法找回。现在不能自助续费，想保留请在这之前" + help + "。" + home
			break
		}
		if n.Kind == "TermSuspended" || n.Kind == "RetentionEnding" || n.Kind == "RetentionExtended" {
			if state != "Suspended" {
				return m, pg.ErrNotFound
			}
			if stopped {
				// By the operator: there is no deadline and no renewal.
				if n.Kind != "TermSuspended" {
					return m, pg.ErrNotFound
				}
				m.Subject = "环境已到期，暂时不能续费"
				m.Text = "环境 " + d.Environment + " 已到期。它此前被管理员停机，处理完之前不能续费，数据会保留。处理完后会再发邮件告诉你续费截止时间，有疑问请联系我们。" + home
				break
			}
			if !s.Now().Before(until) {
				return m, pg.ErrNotFound
			}
			m.Subject = "环境已暂停，请及时续费"
			if n.Kind == "RetentionExtended" {
				m.Subject = "续费已恢复，环境保留期已顺延"
			}
			m.Text = "环境 " + d.Environment + " 可续费至 " + until.UTC().Format(time.RFC3339) + "，逾期将进入销毁流程。" + home
		} else {
			if state != "Active" || !s.Now().Before(end) {
				return m, pg.ErrNotFound
			}
			m.Subject = "工作环境即将到期"
			if n.Kind == "Renewed" {
				m.Subject = "续费已生效"
			}
			m.Text = "环境 " + d.Environment + " 有效至 " + end.UTC().Format(time.RFC3339) + "。请登录查看或续费。" + home
		}
	case pg.NoticeDelivered:
		m.Subject = "环境准备好了"
		m.Text = "你的环境 " + d.Environment + " 准备好了，现在可以连接。\n\n登录后照页面上的步骤做：\n" + home
	case pg.NoticeAnnouncement:
		a, err := s.DB.Announcement(ctx, d.Announcement)
		if err != nil {
			return m, err
		}
		if a.EndsAt != nil && !s.Now().Before(*a.EndsAt) {
			return m, pg.ErrNotFound
		}
		m.Subject = "公告：" + a.Title
		m.Text = a.Body + "\n\n公告也能在这里看：\n" + home
	default:
		return mailer.Mail{}, errUnknownNotice
	}
	m.Text += mailFooter
	return m, nil
}

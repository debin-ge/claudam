package portal

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"claudam/internal/store/pg"
)

// activityShown is how many of a user's own operations are listed.
const activityShown = 100

// deed is one row of what the activity page says (03 §4.12): a fixed
// sentence for a route and an outcome of the audit log. What has no row is not
// shown. The sentence says nothing of the request, only what was done.
type deed struct {
	// route is METHOD and path below Prefix, as in the route table.
	route string
	// result is request_summary.result; empty: any answer below 400.
	result string
	text   string
}

var deeds = []deed{
	{"POST /registrations/complete", "ok", "注册账号"},
	{"POST /session", "ok", "登录"},
	{"GET " + callbackPath, "ok", "用 Google 登录"},
	{"POST /google/complete", "ok", "用 Google 登录"},
	{"POST /google/complete", "linked", "绑定 Google 账号"},
	{"DELETE /me/google", "ok", "解绑 Google 账号"},
	{"DELETE /session", "", "退出登录"},
	{"DELETE /sessions/{session}", "", "让一台设备退出"},
	{"POST /reauth", "wrongCredential", "确认身份时填错了"},
	{"POST /password-resets/complete", "ok", "用邮件里的链接设了新密码"},
	{"PUT /me/password", "ok", "改密码"},
	{"PUT /me/terms", "", "同意新版条款"},
	{"POST /orders", "ordered", "提交订单"},
	{"POST /orders/{order}/cancel", "cancel", "取消订单"},
	{"POST /orders/{order}/checkout", "checkout", "继续付款"},
	{"POST /orders/{order}/reconcile", "reconcile", "核对付款"},
	{"PUT /environments/{id}/access-key", "ok", "换成自己的登录公钥"},
	{"DELETE /environments/{id}/access-key", "ok", "撤销登录密钥"},
	{"POST /environments/{id}/actions/generate-access-key", "ok", "重新生成登录密钥"},
	{"POST /environments/{id}/credentials/access-key/reveal", "ok", "看登录私钥"},
	{"DELETE /environments/{id}/credentials/access-key", "ok", "删掉平台存着的登录私钥"},
	{"POST /environments/{id}/api-keys", "ok", "创建 API 密钥"},
	{"POST /environments/{id}/api-keys/{key}/rotate", "ok", "轮换 API 密钥"},
	{"POST /environments/{id}/api-keys/{key}/reveal", "ok", "看 API 密钥"},
	{"DELETE /environments/{id}/api-keys/{key}", "ok", "删除 API 密钥"},
}

// samePath reports whether path matches a pattern with {names}.
func samePath(pattern, path string) bool {
	p, q := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(p) != len(q) {
		return false
	}
	for i := range p {
		if p[i] != q[i] && !strings.HasPrefix(p[i], "{") {
			return false
		}
	}
	return true
}

// sentence is what the page says about a record; empty: nothing.
func sentence(a pg.UserAudit) string {
	path, ok := strings.CutPrefix(a.Path, Prefix)
	if !ok {
		return ""
	}
	for _, d := range deeds {
		method, pattern, _ := strings.Cut(d.route, " ")
		if method == a.Method && samePath(pattern, path) && ((d.result == "" && a.Status < http.StatusBadRequest) || (d.result != "" && d.result == a.Result)) {
			return d.text
		}
	}
	return ""
}

type activityJSON struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Text    string    `json:"text"`
	Address string    `json:"address"`
}

func (s *Server) listActivity(c *call) error {
	out := []activityJSON{}
	// Records without a sentence take up room, so read on; but not for ever.
	var before int64
	for range 10 {
		list, err := s.DB.UserAudits(c.ctx(), Actor(c.user.ID), before, 2*activityShown)
		if err != nil {
			return err
		}
		for _, a := range list {
			before = a.ID
			text := sentence(a)
			if text == "" {
				continue
			}
			// The record's own number would tell how much goes on elsewhere.
			id := strconv.FormatInt(a.At.UnixMicro(), 36) + "-" + strconv.Itoa(len(out))
			out = append(out, activityJSON{ID: id, At: a.At.UTC(), Text: text, Address: a.Source})
			if len(out) == activityShown {
				return c.ok(map[string]any{"items": out})
			}
		}
		if len(list) < 2*activityShown {
			break
		}
	}
	return c.ok(map[string]any{"items": out})
}

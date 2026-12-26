package api_test

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/api"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// portalAdmin is the operator's API with two users, a (limit 1) and b.
type portalAdmin struct {
	*client
	e      *ctltest.Env
	forgot []string
}

func newPortalAdmin(t *testing.T) *portalAdmin {
	t.Helper()
	x := &portalAdmin{e: ctltest.New(t, 3, 4)}
	x.e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	x.e.AddProxies(10, 6)
	x.e.AddUser("a", 1)
	x.e.Advance(time.Second)
	x.e.AddUser("b", 1)
	srv := httptest.NewServer(api.New(&api.Server{DB: x.e.DB, Keys: x.e.Keys, Sched: x.e.Sched, Tenants: x.e.Tenants, Now: x.e.Now,
		PortalForget: func(id string) { x.forgot = append(x.forgot, id) }}).Handler())
	t.Cleanup(srv.Close)
	x.client = &client{t: t, srv: srv, tok: x.e.Keys.Token}
	return x
}

// want sends a request and checks the status and, for an error, its code
// and details.reason ("Code" or "Code/Reason").
func (x *portalAdmin) want(method, path, body string, status int, code string) map[string]any {
	x.t.Helper()
	got, out := x.do(method, "/api/v1"+path, body, nil)
	e, _ := out["error"].(map[string]any)
	is, _ := e["code"].(string)
	if d, ok := e["details"].(map[string]any); ok && d["reason"] != nil {
		is += "/" + d["reason"].(string)
	}
	if got != status || is != code {
		x.t.Fatalf("%s %s %s: %d %v, want %d %s", method, path, body, got, out, status, code)
	}
	return out
}

func (x *portalAdmin) ids(path string) string {
	x.t.Helper()
	out := x.want("GET", path, "", 200, "")
	var ids []string
	for _, i := range out["items"].([]any) {
		ids = append(ids, i.(map[string]any)["id"].(string))
	}
	return strings.Join(ids, " ")
}

func TestUserRoutes(t *testing.T) {
	x := newPortalAdmin(t)
	for path, want := range map[string]string{
		"/users": "b a", "/users?limit=1": "b", "/users?limit=1&before=b": "a", "/users?q=A%40EXAMPLE": "a", "/users?q=b": "b", "/users?q=%25": "",
		"/users?state=Active": "b a", "/users?state=Disabled": "",
	} {
		if got := x.ids(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if out := x.want("GET", "/users?limit=1", "", 200, ""); out["nextBefore"] != "b" {
		t.Fatalf("%v", out)
	}
	x.want("GET", "/users?state=Gone", "", 400, "SchemaInvalidValue")
	x.want("GET", "/users/zz", "", 404, "NotFound")
	u := x.want("GET", "/users/a", "", 200, "")
	if u["email"] != "a"+"@example.com" || u["hasPassword"] != false || u["googleLinked"] != true || u["tenantLimit"] != 1.0 || u["disabledAt"] != nil || len(u["tenants"].([]any)) != 0 {
		t.Fatalf("%v", u)
	}

	x.want("PATCH", "/users/a", `{"tenantLimit":21}`, 400, "SchemaInvalidValue")
	x.want("PATCH", "/users/a", `{"tenantLimit":-1}`, 400, "SchemaInvalidValue")
	x.want("PATCH", "/users/a", `{"email":"x"}`, 400, "SchemaUnknownField")
	x.want("PATCH", "/users/zz", `{"tenantLimit":2}`, 404, "NotFound")
	if u := x.want("PATCH", "/users/a", `{"tenantLimit":2}`, 200, ""); u["tenantLimit"] != 2.0 || u["disabledAt"] != nil {
		t.Fatalf("%v", u)
	}
	if n := x.e.Count(`SELECT count(*) FROM user_sessions WHERE revoked_at IS NULL`); n != 2 || len(x.forgot) != 0 {
		t.Fatalf("%d sessions, forgot %v", n, x.forgot)
	}
	if u := x.want("PATCH", "/users/a", `{"disabled":true}`, 200, ""); u["disabledAt"] == nil || u["tenantLimit"] != 2.0 {
		t.Fatalf("%v", u)
	}
	if n := x.e.Count(`SELECT count(*) FROM user_sessions WHERE user_id = 'a' AND revoked_at IS NULL`); n != 0 || !slices.Equal(x.forgot, []string{"a"}) {
		t.Fatalf("%d sessions, forgot %v", n, x.forgot)
	}
	if got := x.ids("/users?state=Disabled"); got != "a" {
		t.Fatal(got)
	}
	if u := x.want("PATCH", "/users/a", `{"disabled":false}`, 200, ""); u["disabledAt"] != nil {
		t.Fatalf("%v", u)
	}

	x.want("DELETE", "/users/a", "", 400, "ConfirmationRequired")
	x.want("DELETE", "/users/a?confirm=b", "", 400, "ConfirmationRequired")
	x.e.Exec(`UPDATE user_sessions SET revoked_at = NULL`)
	x.e.Request("r1", "a")
	x.want("DELETE", "/users/a?confirm=a", "", 409, "Conflict/OwnsTenants")
	x.want("POST", "/environment-requests/r1/reject", `{}`, 200, "")
	x.want("DELETE", "/users/a?confirm=a", "", 200, "")
	x.want("DELETE", "/users/a?confirm=a", "", 404, "NotFound")
	if got := x.ids("/users"); got != "b" || !slices.Equal(x.forgot, []string{"a", "a"}) {
		t.Fatalf("%s, forgot %v", got, x.forgot)
	}
	if r := x.want("GET", "/environment-requests", "", 200, "")["items"].([]any)[0].(map[string]any); r["user"] != nil || r["purpose"] != "" || r["state"] != "Rejected" {
		t.Fatalf("%v", r)
	}
}

func TestEnvironmentRequestRoutes(t *testing.T) {
	x := newPortalAdmin(t)
	x.e.Request("r1", "a", "nodejs")
	x.e.Advance(time.Second)
	x.e.Request("r2", "b")
	if st := x.want("GET", "/status/brief", "", 200, "")["portal"].(map[string]any); st["pendingRequests"] != 2.0 || st["enabled"] != false {
		t.Errorf("status/brief: %v", st)
	}
	if st := x.want("GET", "/status", "", 200, "")["portal"].(map[string]any); st["pendingRequests"] != 2.0 || st["enabled"] != false {
		t.Fatalf("%v", st)
	}
	for path, want := range map[string]string{
		"/environment-requests": "r2 r1", "/environment-requests?limit=1&before=r2": "r1", "/environment-requests?user=a": "r1",
		"/environment-requests?state=Pending": "r2 r1", "/environment-requests?state=Approved": "",
	} {
		if got := x.ids(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	x.want("GET", "/environment-requests?state=Open", "", 400, "SchemaInvalidValue")
	r := x.want("GET", "/environment-requests?user=a", "", 200, "")["items"].([]any)[0].(map[string]any)
	if r["purpose"] != "what a wants it for" || fmt.Sprint(r["software"]) != "[nodejs]" || r["tenant"] != nil || r["decidedBy"] != "" || r["user"].(map[string]any)["email"] != "a"+"@example.com" {
		t.Fatalf("%v", r)
	}

	x.want("POST", "/environment-requests/zz/approve", `{}`, 404, "NotFound")
	x.want("POST", "/environment-requests/r1/approve", `{"software":["nope"]}`, 400, "SchemaInvalidValue")
	first := x.want("POST", "/environment-requests/r1/approve", `{}`, 200, "")["tenant"].(map[string]any)
	id := first["id"].(string)
	if again := x.want("POST", "/environment-requests/r1/approve", `{"software":[]}`, 200, "")["tenant"].(map[string]any); again["id"] != id {
		t.Fatalf("%v, then %v", first, again)
	}
	x.want("POST", "/environment-requests/r1/reject", `{}`, 409, "Conflict/AlreadyDecided")
	d := x.want("GET", "/tenants/"+id, "", 200, "")
	if d["owner"].(map[string]any)["id"] != "a" || d["ownership"].(map[string]any)["state"] != "Assigned" || d["ownership"].(map[string]any)["cleanup"] != nil {
		t.Fatalf("%v %v", d["owner"], d["ownership"])
	}
	list := x.want("GET", "/tenants?owner=a", "", 200, "")["tenants"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["owner"].(map[string]any)["email"] != "a"+"@example.com" {
		t.Fatalf("%v", list)
	}
	if got := x.want("GET", "/tenants?owner=b", "", 200, "")["tenants"].([]any); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if u := x.want("GET", "/users/a", "", 200, ""); fmt.Sprint(u["tenants"]) != fmt.Sprintf("[map[id:%s ownershipState:Assigned phase:Scheduled]]", id) {
		t.Fatalf("%v", u["tenants"])
	}

	x.want("POST", "/environment-requests/r2/reject", `{"reason":"a\u0000b"}`, 400, "SchemaInvalidValue")
	x.want("POST", "/environment-requests/r2/reject", `{"reason":"`+strings.Repeat("x", 501)+`"}`, 400, "SchemaInvalidValue")
	if r := x.want("POST", "/environment-requests/r2/reject", `{"reason":" only for the user "}`, 200, ""); r["state"] != "Rejected" || r["reason"] != "only for the user" || r["decidedBy"] != "token" {
		t.Fatalf("%v", r)
	}
	x.want("POST", "/environment-requests/r2/approve", `{}`, 409, "Conflict/AlreadyDecided")
	if auditHolds(t, x.e, "only for the user") {
		t.Error("what the user is told is in the audit log")
	}
	if n := x.e.Count(`SELECT count(*) FROM audit_log WHERE target_kind = 'EnvironmentRequest' AND target_name = 'r2' AND result_status = 200 AND request_summary->>'withReason' = 'true'`); n != 1 {
		t.Errorf("%d audit records", n)
	}
	if st := x.want("GET", "/status", "", 200, "")["portal"].(map[string]any); st["pendingRequests"] != 0.0 {
		t.Fatalf("%v", st)
	}

	// Refusals name what changed since the request.
	x.want("PATCH", "/users/b", `{"tenantLimit":0}`, 200, "")
	x.e.Exec(`UPDATE users SET tenant_limit = 1`)
	x.e.Request("r3", "b")
	x.want("PATCH", "/users/b", `{"tenantLimit":0}`, 200, "")
	x.want("POST", "/environment-requests/r3/approve", `{}`, 409, "Conflict/TenantLimitReached")
	x.want("PATCH", "/users/b", `{"tenantLimit":1,"disabled":true}`, 200, "")
	x.want("POST", "/environment-requests/r3/approve", `{}`, 409, "Conflict/UserDisabled")
}

func TestOwnerRoute(t *testing.T) {
	x := newPortalAdmin(t)
	id := readyTenant(t, x.e)
	path := "/tenants/" + id + "/owner"
	x.want("PUT", path, `{}`, 400, "SchemaMissingField")
	x.want("PUT", path, `{"user":""}`, 400, "SchemaInvalidValue")
	x.want("PUT", path, `{"user":7}`, 400, "SchemaInvalidValue")
	x.want("PUT", path, `{"user":"zz"}`, 404, "NotFound")
	x.want("PUT", "/tenants/zzzz/owner", `{"user":"a"}`, 404, "NotFound")
	x.want("PUT", path, `{"user":null}`, 200, "")
	for range 2 {
		out := x.want("PUT", path, `{"user":"a"}`, 200, "")
		if o := out["ownership"].(map[string]any); out["owner"].(map[string]any)["id"] != "a" || o["state"] != "Assigned" || o["version"] != 1.0 || o["nextOwner"] != nil {
			t.Fatalf("%v", out)
		}
	}
	for range 2 {
		out := x.want("PUT", path, `{"user":"b"}`, 202, "")
		o := out["ownership"].(map[string]any)
		if out["owner"].(map[string]any)["id"] != "a" || o["state"] != "Transferring" || o["nextOwner"].(map[string]any)["id"] != "b" || o["startedAt"] == nil ||
			o["cleanup"].(map[string]any)["data"] != tenants.CleanupPending || len(o["cleanup"].(map[string]any)) != 3 {
			t.Fatalf("%v", out)
		}
	}
	x.want("PUT", path, `{"user":"a"}`, 409, "Conflict/OwnershipPending")
	x.want("PUT", "/tenants/"+id+"/access-key", `{"publicKey":"`+edPub(t)+`"}`, 409, "Conflict/OwnershipPending")
	x.want("DELETE", "/users/b?confirm=b", "", 409, "Conflict/OwnsTenants")
	if o := x.want("PUT", path, `{"user":null}`, 202, "")["ownership"].(map[string]any); o["nextOwner"] != nil {
		t.Fatalf("%v", o)
	}
	x.want("DELETE", "/users/b?confirm=b", "", 200, "")
	x.want("PATCH", "/users/a", `{"disabled":true}`, 200, "")
	x.want("DELETE", "/tenants/"+id+"?confirm="+id+"&grace=0", "", 200, "")
	x.want("PUT", path, `{"user":null}`, 409, resources.CodeConflict)
}

func TestAnnouncementRoutes(t *testing.T) {
	x := newPortalAdmin(t)
	x.want("PATCH", "/users/b", `{"disabled":true}`, 200, "")
	at := func(d time.Duration) string { return x.e.Now().Add(d).Format(time.RFC3339) }
	if out := x.want("GET", "/announcements", "", 200, ""); out["recipients"] != 1.0 || len(out["items"].([]any)) != 0 {
		t.Fatalf("%v", out)
	}
	for name, body := range map[string]string{
		"no body": `{"title":"t"}`, "no title": `{"body":"b"}`, "blank title": `{"title":" ","body":"b"}`, "two lines": `{"title":"a\nb","body":"b"}`,
		"long title": `{"title":"` + strings.Repeat("题", 101) + `","body":"b"}`, "long body": `{"title":"t","body":"` + strings.Repeat("x", 5001) + `"}`,
		"a day": `{"title":"t","body":"b","startsAt":"2027-01-15"}`, "ends before": `{"title":"t","body":"b","endsAt":"` + at(-time.Hour) + `"}`,
		"unknown": `{"title":"t","body":"b","html":true}`,
	} {
		if code, out := x.do("POST", "/api/v1/announcements", body, nil); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	waiting := func() string {
		t.Helper()
		var s string
		if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT coalesce(string_agg(user_id || ' ' || kind || ' ' || extract(epoch FROM next_at - $1)::int, ','), '') FROM mail_outbox`, x.e.Now()).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := x.want("POST", "/announcements", `{"title":" 标题 ","body":"一\n二"}`, 201, "")
	if first["title"] != "标题" || first["body"] != "一\n二" || first["endsAt"] != nil || waiting() != "" {
		t.Fatalf("%v, waiting %q", first, waiting())
	}
	// With mail, for later: it waits for the start and moves with it.
	later := x.want("POST", "/announcements", `{"title":"t","body":"b","startsAt":"`+at(time.Hour)+`","endsAt":"`+at(3*time.Hour)+`","sendMail":true}`, 201, "")
	id := later["id"].(string)
	if got := waiting(); !strings.HasPrefix(got, "a "+pg.NoticeAnnouncement+" 3") || strings.Contains(got, ",") {
		t.Fatal(got)
	}
	if got := x.ids("/announcements"); got != id+" "+first["id"].(string) {
		t.Fatal(got)
	}
	x.want("PATCH", "/announcements/"+id, `{"startsAt":"`+at(4*time.Hour)+`"}`, 400, "SchemaInvalidValue")
	x.want("PATCH", "/announcements/"+id, `{"endsAt":7}`, 400, "SchemaInvalidValue")
	x.want("PATCH", "/announcements/zz", `{"title":"x"}`, 404, "NotFound")
	if out := x.want("PATCH", "/announcements/"+id, `{"startsAt":"`+at(4*time.Hour)+`","endsAt":null,"title":"x"}`, 200, ""); out["endsAt"] != nil || out["title"] != "x" || out["body"] != "b" {
		t.Fatalf("%v", out)
	}
	if got := waiting(); !strings.HasPrefix(got, "a "+pg.NoticeAnnouncement+" 14") {
		t.Fatal(got)
	}
	x.want("DELETE", "/announcements/"+id, "", 200, "")
	x.want("DELETE", "/announcements/"+id, "", 404, "NotFound")
	if got := waiting(); got != "" {
		t.Fatalf("still waiting: %s", got)
	}
}

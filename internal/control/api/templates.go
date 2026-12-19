package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/guest/apapi"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Templates (03 §4.4, M4-09): the control plane picks the name, the VMID
// and the build address, fills the defaults and declares the Template.

// workRecipeVersion is the work template recipe the agent carries (04
// §8.5); the gateway's and the access point's come from gwapi and apapi.
const workRecipeVersion = 1

func init() { extraRoutes = append(extraRoutes, (*Server).routesTemplates) }

func (s *Server) routesTemplates() {
	s.handle("GET /api/v1/templates", s.listTemplates)
	s.handle("POST /api/v1/templates", s.postTemplate)
	s.handle("POST /api/v1/templates/{name}/actions/retry", s.retryTemplate)
	s.handle("DELETE /api/v1/templates/{name}", s.deleteTemplate)
	s.handle("PUT /api/v1/hosts/{h}/default-templates", s.putDefaultTemplates)
}

// Template sizes (04 §5.3). A work template keeps the image's own disk
// (about 3.5 GiB); tenants size their work VMs themselves. An access point
// template's build VM is 1 core, 512 MiB, 4 GiB (03 §4.4, 04 §14.9).
var (
	gatewayTemplateSizes = resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 2}
	workTemplateSizes    = resources.Sizes{Cores: 2, MemoryMiB: 4096, DiskGiB: 4}
	accessTemplateSizes  = resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 4}
)

type artifactReq struct {
	URL      string `json:"url"`
	Checksum string `json:"checksum" claudam:"optional"`
}

type postTemplateReq struct {
	Host    string       `json:"host"`
	Role    string       `json:"role"`
	Image   artifactReq  `json:"image"`
	SingBox *artifactReq `json:"singBox" claudam:"optional"`
}

type templateView struct {
	Host               string          `json:"host"`
	Name               string          `json:"name"`
	Role               string          `json:"role"`
	VMID               int             `json:"vmid"`
	State              string          `json:"state"`
	Generation         int64           `json:"generation"`
	ObservedGeneration int64           `json:"observedGeneration"`
	Phase              string          `json:"phase"`
	Default            bool            `json:"default"`
	UsedBy             templateUsedBy  `json:"usedBy"`
	Status             json.RawMessage `json:"status,omitempty"`
}

// templateUsedBy is who keeps a template from being deleted (03 §4.4,
// §4.9): it can go when tenants is 0, accessPoint is null and it is not a
// default.
type templateUsedBy struct {
	Tenants     int     `json:"tenants"`
	AccessPoint *string `json:"accessPoint"`
}

// listTemplates returns every host's templates with the mirrored status.
func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	hosts, err := s.DB.ListHosts(ctx)
	if err != nil {
		return err
	}
	out := []templateView{}
	for _, h := range hosts {
		gw, work, err := s.DB.DefaultTemplates(ctx, h.Name)
		if err != nil {
			return err
		}
		tpls, err := s.hostTemplates(ctx, h.Name)
		if err != nil {
			return err
		}
		use, err := s.templateUses(ctx, h.Name)
		if err != nil {
			return err
		}
		for _, t := range tpls {
			v := templateView{Host: h.Name, Name: t.res.Name, Role: t.spec.Role, VMID: t.spec.VMID, State: t.spec.State,
				Generation: t.res.Generation, Phase: t.phase, Default: t.res.Name == gw || t.res.Name == work,
				UsedBy: templateUsedBy{Tenants: use.tenants[t.res.Name]}}
			if use.apName != "" && use.apTemplate == t.res.Name {
				ap := use.apName
				v.UsedBy.AccessPoint = &ap
			}
			if st, err := s.DB.GetStatus(ctx, h.Name, resources.KindTemplate, t.res.Name); err == nil {
				v.ObservedGeneration, v.Status = st.ObservedGeneration, st.Status
			}
			out = append(out, v)
		}
	}
	return OK(w, map[string]any{"templates": out})
}

type hostTemplate struct {
	res   pg.Resource
	spec  resources.TemplateSpec
	phase string // mirrored phase, "" before the first status
}

// hostTemplates lists the host's templates not purged from the agent.
func (s *Server) hostTemplates(ctx context.Context, host string) ([]hostTemplate, error) {
	rs, err := s.DB.ListResources(ctx, host)
	if err != nil {
		return nil, err
	}
	var out []hostTemplate
	for _, r := range rs {
		if r.Kind != resources.KindTemplate || r.DeletedAt != nil {
			continue
		}
		var t hostTemplate
		t.res = r
		if err := json.Unmarshal(r.SpecBytes, &t.spec); err != nil {
			return nil, err
		}
		if st, err := s.DB.GetStatus(ctx, host, resources.KindTemplate, r.Name); err == nil && st.ObservedGeneration == r.Generation {
			t.phase = st.Phase
		}
		out = append(out, t)
	}
	return out, nil
}

// postTemplate declares a new template version on a host.
func (s *Server) postTemplate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req postTemplateReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	Target(r, resources.KindTemplate, "")
	h, err := s.loadHost(ctx, req.Host)
	if err != nil {
		return err
	}
	var prefix string
	switch req.Role {
	case resources.RoleGateway:
		prefix = "gw"
		if req.SingBox == nil || req.SingBox.Checksum == "" {
			return invalid("singBox", "a gateway template needs singBox.url and singBox.checksum")
		}
	case resources.RoleWork, resources.RoleAccess:
		prefix = map[string]string{resources.RoleWork: "work", resources.RoleAccess: "ap"}[req.Role]
		if req.SingBox != nil {
			return invalid("singBox", "only gateway templates carry sing-box")
		}
	default:
		return invalid("role", "role must be Gateway, Work or Access")
	}
	filename, err := importFilename(req.Image.URL)
	if err != nil {
		return err
	}
	checksum := req.Image.Checksum
	if checksum == "" {
		if req.Role != resources.RoleWork {
			return invalid("image.checksum", "required for gateway and access point images")
		}
		// 03 §4.4: the Ubuntu checksum is read once from the release
		// directory and fixed in the spec.
		if checksum, err = s.ubuntuChecksum(ctx, req.Image.URL); err != nil {
			return err
		}
	}
	tpls, err := s.hostTemplates(ctx, h.Name)
	if err != nil {
		return err
	}
	addr, err := freeBuildAddress(h.HostNumber, tpls)
	if err != nil {
		return err
	}
	spec := resources.TemplateSpec{State: resources.StatePresent, Role: req.Role, Storage: "local", BuildAddress: addr,
		Image:  resources.ImageSpec{URL: req.Image.URL, Checksum: checksum, Filename: filename},
		Recipe: resources.RecipeSpec{Version: workRecipeVersion}, Sizes: workTemplateSizes}
	switch req.Role {
	case resources.RoleGateway:
		spec.Sizes = gatewayTemplateSizes
		spec.Recipe.Version = gwapi.RecipeVersion
		spec.Recipe.SingBox = &resources.ArtifactRef{URL: req.SingBox.URL, Checksum: req.SingBox.Checksum}
	case resources.RoleAccess:
		spec.Sizes = accessTemplateSizes
		spec.Recipe.Version = apapi.RecipeVersion
	}
	now := s.Now().UTC()
	var name string
	var gen int64
	if err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		if name, spec.VMID, err = pg.AllocateTemplate(ctx, tx, h.Name, h.HostNumber, prefix, now.Year(), int(now.Month())); err != nil {
			return err
		}
		if err := resources.ValidateTemplate(name, &spec); err != nil {
			return err
		}
		b, err := resources.Canonicalize(spec)
		if err != nil {
			return err
		}
		gen, _, err = pg.PutResource(ctx, tx, h.Name, resources.KindTemplate, name, b, nil)
		return err
	}); err != nil {
		if errors.Is(err, pg.ErrTemplateRangeFull) {
			return Errorf(http.StatusConflict, resources.CodeConflict, "host %s has no template VMID left", h.Name)
		}
		return err
	}
	Target(r, resources.KindTemplate, name)
	if s.Sync != nil {
		s.Sync.Kick(h.Name)
	}
	return Created(w, map[string]any{"host": h.Name, "name": name, "generation": gen, "spec": spec})
}

var importSuffixRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,110}$`)

// importFilename is the import file name of an image URL: PVE's import
// content only takes .qcow2/.raw/.vmdk/.ova names, so Ubuntu's .img
// (qcow2 inside) is renamed (02 §3.1; 07 §2.1).
func importFilename(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", invalid("image.url", "must be an https URL")
	}
	base := path.Base(u.Path)
	switch {
	case strings.HasSuffix(base, ".qcow2"):
	case strings.HasSuffix(base, ".img"):
		base = strings.TrimSuffix(base, ".img") + ".qcow2"
	default:
		return "", invalid("image.url", "the image must be a .qcow2 or .img file")
	}
	if !importSuffixRe.MatchString(base) {
		return "", invalid("image.url", "unusable file name %q", base)
	}
	return base, nil
}

// freeBuildAddress picks .2–.9 of gwout not held by a template still being
// built (04 §8.2). A template holds its address until it is Ready.
func freeBuildAddress(hostNumber int, tpls []hostTemplate) (string, error) {
	held := map[string]bool{}
	for _, t := range tpls {
		if t.spec.State == resources.StatePresent && t.phase != resources.TemplateReady {
			held[t.spec.BuildAddress] = true
		}
	}
	for n := core.BuildAddrFirst; n <= core.BuildAddrLast; n++ {
		if a := core.BuildAddress(hostNumber, n); !held[a] {
			return a, nil
		}
	}
	return "", Errorf(http.StatusConflict, resources.CodeConflict, "all build addresses are held by templates still being built")
}

// FetchLimit bounds the checksum file read from the image site.
const FetchLimit = 1 << 20

// TODO(owner): the checksum file is fetched directly from claudam-control's
// container, not through CLAUDAM_AGENT_PROXY (TODO-owner.md M4).
func (s *Server) fetch(ctx context.Context, u string) ([]byte, error) {
	if s.Fetch != nil {
		return s.Fetch(ctx, u)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, FetchLimit))
}

var sumLineRe = regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`)

// ubuntuChecksum reads SHA256SUMS next to the image (03 §4.4).
func (s *Server) ubuntuChecksum(ctx context.Context, imageURL string) (string, error) {
	u, _ := url.Parse(imageURL)
	file := path.Base(u.Path)
	sums := *u
	sums.Path = path.Dir(u.Path) + "/SHA256SUMS"
	sums.RawQuery, sums.Fragment = "", ""
	b, err := s.fetch(ctx, sums.String())
	if err != nil {
		return "", Errorf(http.StatusBadGateway, resources.CodeUnavailable, "reading %s: %v", sums.String(), err)
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		m := sumLineRe.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m != nil && m[2] == file {
			return "sha256:" + m[1], nil
		}
	}
	return "", Errorf(http.StatusBadGateway, resources.CodeUnavailable, "%s has no checksum for %s", sums.String(), file)
}

// findTemplate resolves a template name to its host (names are unique
// across hosts); host, when given, must match.
func (s *Server) findTemplate(ctx context.Context, name, host string) (hostTemplate, error) {
	hosts, err := s.DB.ListHosts(ctx)
	if err != nil {
		return hostTemplate{}, err
	}
	for _, h := range hosts {
		if host != "" && h.Name != host {
			continue
		}
		tpls, err := s.hostTemplates(ctx, h.Name)
		if err != nil {
			return hostTemplate{}, err
		}
		for _, t := range tpls {
			if t.res.Name == name {
				return t, s.CheckHostWritable(ctx, h.Name)
			}
		}
	}
	return hostTemplate{}, Errorf(http.StatusNotFound, resources.CodeNotFound, "no template %s", name)
}

func (s *Server) retryTemplate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("name")
	Target(r, resources.KindTemplate, name)
	p := &resources.RetryParams{}
	if err := DecodeJSON(r, p); err != nil {
		return err
	}
	if p.Scope != resources.RetryScopeSteps {
		return invalid("scope", "templates only retry Steps")
	}
	t, err := s.findTemplate(ctx, name, r.URL.Query().Get("host"))
	if err != nil {
		return err
	}
	id, err := s.InsertAction(ctx, t.res.Host, resources.ActionRetry, resources.KindTemplate, name, resources.GenerationPre{Generation: t.res.Generation}, p)
	if err != nil {
		return err
	}
	return Accepted(w, map[string]any{"actionId": id})
}

// deleteTemplate sets the template Absent; refused while a tenant uses it
// (02 §3.1) or it is a default of its host.
func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("name")
	host := r.URL.Query().Get("host")
	Target(r, resources.KindTemplate, name)
	if host == "" {
		return invalid("host", "host is required")
	}
	t, err := s.findTemplate(ctx, name, host)
	if err != nil {
		return err
	}
	use, err := s.templateUses(ctx, host)
	if err != nil {
		return err
	}
	if user := use.firstUser[name]; user != "" {
		return &HTTPError{Status: http.StatusConflict, Err: resources.Errf(resources.CodeTemplateInUse, "template %s is used by tenant %s", name, user).WithDetail("tenant", user)}
	}
	if use.apName != "" && use.apTemplate == name {
		return &HTTPError{Status: http.StatusConflict, Err: resources.Errf(resources.CodeTemplateInUse, "template %s is used by access point %s", name, use.apName).
			WithDetail("accessPoint", use.apName)}
	}
	gw, work, err := s.DB.DefaultTemplates(ctx, host)
	if err != nil {
		return err
	}
	if name == gw || name == work {
		return Errorf(http.StatusConflict, resources.CodeConflict, "template %s is a default template of %s", name, host)
	}
	spec := t.spec
	spec.State = resources.StateAbsent
	b, err := resources.Canonicalize(spec)
	if err != nil {
		return err
	}
	var gen int64
	if err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		gen, _, err = pg.PutResource(ctx, tx, host, resources.KindTemplate, name, b, nil)
		return err
	}); err != nil {
		return err
	}
	if s.Sync != nil {
		s.Sync.Kick(host)
	}
	return OK(w, map[string]any{"generation": gen})
}

// templateUse is who uses a host's templates (03 §4.4): tenants whose
// spec is Present and names the template, pending deletion included, with
// the first one found; and the live access point when it is Present.
type templateUse struct {
	tenants            map[string]int
	firstUser          map[string]string
	apName, apTemplate string
}

func (s *Server) templateUses(ctx context.Context, host string) (templateUse, error) {
	use := templateUse{tenants: map[string]int{}, firstUser: map[string]string{}}
	rs, err := s.DB.ListResources(ctx, host)
	if err != nil {
		return use, err
	}
	for _, r := range rs {
		if r.Kind != resources.KindTenant || r.DeletedAt != nil {
			continue
		}
		var t resources.TenantSpec
		if err := json.Unmarshal(r.SpecBytes, &t); err != nil {
			return use, err
		}
		if t.State != resources.StatePresent {
			continue
		}
		for _, name := range uniq(t.Templates.Gateway, t.Templates.Work) {
			use.tenants[name]++
			if use.firstUser[name] == "" {
				use.firstUser[name] = r.Name
			}
		}
	}
	ap, err := tenants.LiveAccessPoint(ctx, s.DB.Pool, host)
	switch {
	case err == nil && ap.Spec.State == resources.StatePresent:
		use.apName, use.apTemplate = ap.Name, ap.Spec.Template
	case err != nil && !errors.Is(err, pg.ErrNotFound):
		return use, err
	}
	return use, nil
}

func uniq(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

type defaultTemplatesReq struct {
	Gateway string `json:"gateway"`
	Work    string `json:"work"`
}

// putDefaultTemplates sets the templates new tenants of a host use. Both
// must be Present templates of that host with the matching role.
func (s *Server) putDefaultTemplates(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.PathValue("h")
	Target(r, resources.KindHostConfig, host)
	var req defaultTemplatesReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if _, err := s.loadHost(ctx, host); err != nil {
		return err
	}
	tpls, err := s.hostTemplates(ctx, host)
	if err != nil {
		return err
	}
	for _, c := range []struct{ field, name, role string }{{"gateway", req.Gateway, resources.RoleGateway}, {"work", req.Work, resources.RoleWork}} {
		ok := false
		for _, t := range tpls {
			if t.res.Name == c.name && t.spec.Role == c.role && t.spec.State == resources.StatePresent {
				ok = true
			}
		}
		if !ok {
			return invalid(c.field, "%q is not a present %s template of %s", c.name, c.role, host)
		}
	}
	if err := s.DB.SetDefaultTemplates(ctx, host, req.Gateway, req.Work); err != nil {
		return err
	}
	return OK(w, map[string]any{"gateway": req.Gateway, "work": req.Work})
}

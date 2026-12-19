package fakepve

import (
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Storage is a simulated storage.
type Storage struct {
	ID         string
	Type       string // dir, lvmthin
	Path       string
	Content    string
	TotalBytes int64
	Active     bool
	Disabled   bool
	volumes    map[string]*Volume
}

// Volume is a volume on a storage.
type Volume struct {
	VolID   string
	VMID    int
	Size    int64
	Format  string
	Content string // images, iso, import, vztmpl, backup
	Data    []byte
}

// Disk is a node block device (for DataDiskReady).
type Disk struct {
	DevPath string
	ByID    string
	Size    int64
	Used    string // "" when unused
	Model   string
	Wearout int
	// Mount is set when PVE formatted and mounted it (disks/directory).
	Mount string
	// Signature simulates a leftover filesystem/partition-table signature
	// that wipefs reports although lsblk shows nothing.
	Signature string
}

// AddStorage adds a storage definition.
func (s *Server) AddStorage(st Storage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.volumes == nil {
		st.volumes = map[string]*Volume{}
	}
	v := st
	s.storages[st.ID] = &v
}

// AddVolume puts a volume on a storage (test setup).
func (s *Server) AddVolume(storage string, v Volume) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vv := v
	s.storages[storage].volumes[v.VolID] = &vv
}

// Volumes lists volume ids on a storage.
func (s *Server) Volumes(storage string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if st := s.storages[storage]; st != nil {
		for id := range st.volumes {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SetStorageActive toggles a storage online/offline.
func (s *Server) SetStorageActive(id string, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.storages[id]; st != nil {
		st.Active = active
	}
}

// StorageContent returns the configured content types of a storage.
func (s *Server) StorageContent(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.storages[id]; st != nil {
		return st.Content
	}
	return ""
}

func (s *Server) volumeLocked(volid string) *Volume {
	i := strings.Index(volid, ":")
	if i < 0 {
		return nil
	}
	st := s.storages[volid[:i]]
	if st == nil {
		return nil
	}
	return st.volumes[volid]
}

func (s *Server) volumeExistsLocked(volid string) bool { return s.volumeLocked(volid) != nil }

func (s *Server) used(st *Storage) int64 {
	var n int64
	for _, v := range st.volumes {
		n += v.Size
	}
	return n
}

func (s *Server) routeStorageConfig(q req, p []string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(p) == 0 {
		switch q.method {
		case http.MethodGet:
			var out []any
			for _, id := range s.storageIDs() {
				out = append(out, s.storageConf(s.storages[id]))
			}
			return out, nil
		case http.MethodPost:
			id := q.get("storage")
			if id == "" {
				return nil, paramErr("storage", "property is missing and it is not optional")
			}
			if s.storages[id] != nil {
				return nil, errf(500, "storage ID '%s' already defined", id)
			}
			s.storages[id] = &Storage{ID: id, Type: q.get("type"), Path: q.get("path"), Content: q.get("content"), TotalBytes: 1 << 40, Active: true, volumes: map[string]*Volume{}}
			return nil, nil
		}
		return nil, errf(501, "not implemented")
	}
	st := s.storages[p[0]]
	if st == nil {
		return nil, errf(500, "storage '%s' does not exist", p[0])
	}
	switch q.method {
	case http.MethodGet:
		return s.storageConf(st), nil
	case http.MethodPut:
		if q.has("content") {
			st.Content = q.get("content")
		}
		if q.has("disable") {
			st.Disabled = q.bool("disable")
		}
		return nil, nil
	}
	return nil, errf(501, "not implemented")
}

func (s *Server) storageIDs() []string {
	var ids []string
	for id := range s.storages {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (s *Server) storageConf(st *Storage) map[string]any {
	m := map[string]any{"storage": st.ID, "type": st.Type, "content": st.Content, "digest": "x"}
	if st.Path != "" {
		m["path"] = st.Path
	}
	if st.Disabled {
		m["disable"] = 1
	}
	return m
}

var importNameRE = regexp.MustCompile(`\.(qcow2|raw|vmdk|ova|ovf|vmx|img)$`)

func (s *Server) routeNodeStorage(q req, p []string) (any, error) {
	if len(p) == 0 {
		s.mu.Lock()
		defer s.mu.Unlock()
		var out []any
		for _, id := range s.storageIDs() {
			st := s.storages[id]
			out = append(out, map[string]any{"storage": id, "type": st.Type, "content": st.Content, "total": st.TotalBytes,
				"used": s.used(st), "avail": st.TotalBytes - s.used(st), "active": b2i(st.Active), "enabled": b2i(!st.Disabled)})
		}
		return out, nil
	}
	s.mu.Lock()
	st := s.storages[p[0]]
	s.mu.Unlock()
	if st == nil {
		return nil, errf(500, "storage '%s' does not exist", p[0])
	}
	if len(p) == 1 {
		return []any{map[string]any{"subdir": "status"}, map[string]any{"subdir": "content"}}, nil
	}
	switch p[1] {
	case "status":
		s.mu.Lock()
		defer s.mu.Unlock()
		if !st.Active {
			return nil, errf(500, "storage '%s' is not online", st.ID)
		}
		return map[string]any{"type": st.Type, "content": st.Content, "total": st.TotalBytes, "used": s.used(st),
			"avail": st.TotalBytes - s.used(st), "active": b2i(st.Active), "enabled": b2i(!st.Disabled)}, nil
	case "content":
		return s.storageContent(q, st, p[2:])
	case "download-url":
		return s.downloadURL(q, st)
	case "upload":
		return s.upload(q, st)
	}
	return nil, errf(501, "not implemented: %s", q.path)
}

func (s *Server) storageContent(q req, st *Storage, p []string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !st.Active {
		return nil, errf(500, "storage '%s' is not online", st.ID)
	}
	if len(p) == 0 {
		vmid := q.get("vmid")
		content := q.get("content")
		out := []any{}
		ids := make([]string, 0, len(st.volumes))
		for id := range st.volumes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			v := st.volumes[id]
			if vmid != "" && strconv.Itoa(v.VMID) != vmid {
				continue
			}
			if content != "" && v.Content != content {
				continue
			}
			m := map[string]any{"volid": v.VolID, "size": v.Size, "format": v.Format, "content": v.Content}
			if v.VMID != 0 {
				m["vmid"] = v.VMID
			}
			out = append(out, m)
		}
		return out, nil
	}
	volid, _ := url.PathUnescape(strings.Join(p, "/"))
	if !strings.Contains(volid, ":") {
		volid = st.ID + ":" + volid
	}
	v := st.volumes[volid]
	if v == nil {
		return nil, errf(500, "volume '%s' does not exist", volid)
	}
	switch q.method {
	case http.MethodGet:
		return map[string]any{"path": st.Path + "/" + volid, "size": v.Size, "format": v.Format}, nil
	case http.MethodDelete:
		for _, vm := range s.vms {
			for _, val := range vm.Config {
				if strings.HasPrefix(val, volid+",") || val == volid {
					return nil, errf(500, "volume '%s' is in use by VM %d", volid, vm.VMID)
				}
			}
		}
		// The task id is "<vmid>@<storage>" for an owned volume, else the
		// storage (pve-storage Content.pm, 07 §2.1).
		tid := st.ID
		if v.VMID != 0 {
			tid = strconv.Itoa(v.VMID) + "@" + st.ID
		}
		t := s.startTask("imgdel", tid, func() string {
			delete(st.volumes, volid)
			return "OK"
		})
		return t.UPID, nil
	}
	return nil, errf(501, "not implemented")
}

var allowedUploadContent = map[string]bool{"iso": true, "vztmpl": true, "import": true}

func (s *Server) downloadURL(q req, st *Storage) (any, error) {
	content := q.get("content")
	if !allowedUploadContent[content] {
		return nil, paramErr("content", "value '"+content+"' does not have a value in the enumeration 'iso, vztmpl, import'")
	}
	name := q.get("filename")
	if content == "import" && !importNameRE.MatchString(name) {
		return nil, paramErr("filename", "invalid filename for import content")
	}
	if q.get("url") == "" {
		return nil, paramErr("url", "property is missing and it is not optional")
	}
	if q.has("checksum") != q.has("checksum-algorithm") {
		return nil, paramErr("checksum-algorithm", "both checksum and checksum-algorithm are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	volid := st.ID + ":" + content + "/" + name
	t := s.startTask("download", st.ID, func() string {
		// A checksum starting with "bad" stands for one that does not
		// match (pve-common download_file_from_url, 07 §2.1).
		if strings.HasPrefix(q.get("checksum"), "bad") {
			return "checksum mismatch: got '0' != expect '" + q.get("checksum") + "'"
		}
		st.volumes[volid] = &Volume{VolID: volid, Size: 600 << 20, Format: "qcow2", Content: content}
		return "OK"
	})
	return t.UPID, nil
}

func (s *Server) upload(q req, st *Storage) (any, error) {
	content := q.get("content")
	if !allowedUploadContent[content] {
		return nil, paramErr("content", "value '"+content+"' does not have a value in the enumeration 'iso, vztmpl, import'")
	}
	if q.upload == nil {
		return nil, paramErr("filename", "missing file")
	}
	name := q.upload.name
	s.mu.Lock()
	defer s.mu.Unlock()
	volid := st.ID + ":" + content + "/" + name
	data := q.upload.data
	t := s.startTask("imgcopy", st.ID, func() string {
		st.volumes[volid] = &Volume{VolID: volid, Size: int64(len(data)), Format: "raw", Content: content, Data: data}
		return "OK"
	})
	return t.UPID, nil
}

// VolumeData returns the bytes of an uploaded volume.
func (s *Server) VolumeData(volid string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.volumeLocked(volid)
	if v == nil {
		return nil, false
	}
	return v.Data, true
}

// ---------- pools ----------

// Pool is a resource pool.
type Pool struct {
	ID      string
	members map[int]bool
	// storage members (07 §2.30: a pool holding one is not empty).
	storage map[string]bool
}

// AddPoolStorage makes a storage a member of a pool (someone did it in the
// web UI).
func (s *Server) AddPoolStorage(pool, storeID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pools[pool]; p != nil {
		if p.storage == nil {
			p.storage = map[string]bool{}
		}
		p.storage[storeID] = true
	}
}

// PoolOf returns the pool a VM is in, "" if none.
func (s *Server) PoolOf(vmid int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pools {
		if p.members[vmid] {
			return id
		}
	}
	return ""
}

// PoolIDs lists pools.
func (s *Server) PoolIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.pools {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (s *Server) routePools(q req, p []string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(p) == 0 {
		switch q.method {
		case http.MethodGet:
			// Pool.pm index: members only with poolid, optionally only
			// of one type; without poolid each entry is just the id
			// (07 §2.19).
			if !q.has("poolid") {
				if q.has("type") {
					return nil, errf(501, "not implemented: type without poolid")
				}
				out := []any{}
				for _, id := range s.sortedPools() {
					out = append(out, map[string]any{"poolid": id})
				}
				return out, nil
			}
			id := q.get("poolid")
			pool := s.pools[id]
			if pool == nil {
				return nil, errf(500, "pool '%s' does not exist", id)
			}
			var members []any
			switch q.get("type") {
			case "":
				members = append(s.poolMembers(pool), s.poolStorage(pool)...)
			case "qemu":
				members = s.poolMembers(pool)
			case "storage":
				members = s.poolStorage(pool)
			case "lxc":
				members = []any{}
			default:
				return nil, errf(501, "not implemented: type %q", q.get("type"))
			}
			return []any{map[string]any{"poolid": id, "members": members}}, nil
		case http.MethodPost:
			id := q.get("poolid")
			if id == "" {
				return nil, paramErr("poolid", "property is missing")
			}
			if s.pools[id] != nil {
				return nil, errf(500, "create pool failed: pool '%s' already exists", id)
			}
			s.pools[id] = &Pool{ID: id, members: map[int]bool{}}
			return nil, nil
		case http.MethodPut:
			return s.updatePool(q, q.get("poolid"))
		case http.MethodDelete:
			return s.deletePool(q.get("poolid"))
		}
	}
	switch q.method {
	case http.MethodPut:
		// The deprecated PUT /pools/{poolid} (07 §2.30).
		return s.updatePool(q, p[0])
	case http.MethodDelete:
		return s.deletePool(p[0])
	}
	pool := s.pools[p[0]]
	if pool == nil {
		return nil, errf(500, "pool '%s' does not exist", p[0])
	}
	if q.method == http.MethodGet {
		return map[string]any{"members": s.poolMembers(pool)}, nil
	}
	return nil, errf(501, "not implemented")
}

// poolMembers lists a pool's VMs as PVE does, sorted by VMID, never nil.
// The caller holds s.mu.
func (s *Server) poolMembers(pool *Pool) []any {
	var ids []int
	for id := range pool.members {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	out := []any{}
	for _, id := range ids {
		m := map[string]any{"type": "qemu", "id": "qemu/" + strconv.Itoa(id), "vmid": id, "node": s.Node}
		if vm := s.vms[id]; vm != nil {
			m["name"] = vm.Name
		}
		out = append(out, m)
	}
	return out
}

// poolStorage lists a pool's storage members. The caller holds s.mu.
func (s *Server) poolStorage(pool *Pool) []any {
	var ids []string
	for id := range pool.storage {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []any{}
	for _, id := range ids {
		out = append(out, map[string]any{"type": "storage", "id": "storage/" + s.Node + "/" + id, "storage": id, "node": s.Node})
	}
	return out
}

// updatePool is pve-manager 9.3.1 Pool.pm update_pool for VMs (07 §2.30):
// a VM already in the pool is an error; one in another pool needs
// allow-move and is taken out of it. The caller holds s.mu.
func (s *Server) updatePool(q req, id string) (any, error) {
	if id == "" {
		return nil, paramErr("poolid", "property is missing")
	}
	pool := s.pools[id]
	if pool == nil {
		return nil, errf(500, "update pools failed: pool '%s' does not exist", id)
	}
	if q.has("storage") || q.has("network") {
		return nil, errf(501, "not implemented: storage and network members")
	}
	for _, v := range strings.Split(q.get("vms"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		vmid, err := strconv.Atoi(v)
		if err != nil {
			return nil, paramErr("vms", "invalid format - value does not look like a valid VM ID")
		}
		if q.bool("delete") {
			if !pool.members[vmid] {
				return nil, errf(500, "update pools failed: VM %d is not a pool member", vmid)
			}
			delete(pool.members, vmid)
			if vm := s.vms[vmid]; vm != nil {
				vm.Pool = ""
			}
			continue
		}
		if pool.members[vmid] {
			return nil, errf(500, "update pools failed: VM %d is already a pool member", vmid)
		}
		for other, p := range s.pools {
			if p.members[vmid] {
				if !q.bool("allow-move") {
					return nil, errf(500, "update pools failed: VM %d belongs already to pool '%s' and 'allow-move' is not set", vmid, other)
				}
				delete(p.members, vmid)
			}
		}
		pool.members[vmid] = true
		if vm := s.vms[vmid]; vm != nil {
			vm.Pool = id
		}
	}
	return nil, nil
}

// deletePool is Pool.pm delete_pool: only an empty pool (destroyed guests
// do not count). The caller holds s.mu.
func (s *Server) deletePool(id string) (any, error) {
	pool := s.pools[id]
	if pool == nil {
		return nil, errf(500, "delete pool failed: pool '%s' does not exist", id)
	}
	var ids []int
	for vmid := range pool.members {
		ids = append(ids, vmid)
	}
	sort.Ints(ids)
	for _, vmid := range ids {
		if s.vms[vmid] != nil {
			return nil, errf(500, "delete pool failed: pool '%s' is not empty (contains VM %d)", id, vmid)
		}
	}
	for st := range pool.storage {
		return nil, errf(500, "delete pool failed: pool '%s' is not empty (contains storage '%s')", id, st)
	}
	delete(s.pools, id)
	return nil, nil
}

// poolName is pve-access-control's pve-poolid format (verify_poolname).
var poolName = regexp.MustCompile(`^[A-Za-z0-9.\-_]+(?:/[A-Za-z0-9.\-_]+){0,2}$`)

// checkPoolParam validates a pool parameter the way JSONSchema does for
// pve-poolid: only an absent value skips the check, so an explicit empty
// string is a parameter error (07 §2.19).
func checkPoolParam(q req) error {
	if !q.has("pool") {
		return nil
	}
	v := q.get("pool")
	if len(perlSplit(v, "/")) > 3 {
		return paramErr("pool", "invalid format - pool name '"+v+"' nested too deeply (max levels = 3)")
	}
	if !poolName.MatchString(v) {
		return paramErr("pool", "invalid format - pool name '"+v+"' contains invalid characters")
	}
	return nil
}

// perlSplit splits like Perl's split with a literal separator: trailing
// empty fields are dropped.
func perlSplit(s, sep string) []string {
	f := strings.Split(s, sep)
	for len(f) > 0 && f[len(f)-1] == "" {
		f = f[:len(f)-1]
	}
	return f
}

func (s *Server) sortedPools() []string {
	var out []string
	for id := range s.pools {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// ---------- disks ----------

func (s *Server) routeDisks(q req, p []string) (any, error) {
	if len(p) == 0 {
		return nil, errf(501, "not implemented")
	}
	switch p[0] {
	case "list":
		s.mu.Lock()
		defer s.mu.Unlock()
		out := []any{}
		for _, d := range s.disks {
			out = append(out, map[string]any{"devpath": d.DevPath, "by_id_link": d.ByID, "size": d.Size, "used": d.Used, "model": d.Model, "wearout": d.Wearout})
		}
		return out, nil
	case "directory":
		if q.method != http.MethodPost {
			return nil, errf(501, "not implemented")
		}
		dev, name := q.get("device"), q.get("name")
		fs := q.get("filesystem")
		if fs != "" && fs != "ext4" && fs != "xfs" {
			return nil, paramErr("filesystem", "value must be ext4 or xfs")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var disk *Disk
		for i := range s.disks {
			if s.disks[i].DevPath == dev {
				disk = &s.disks[i]
			}
		}
		if disk == nil {
			return nil, errf(500, "no such disk '%s'", dev)
		}
		if disk.Used != "" {
			return nil, errf(500, "disk '%s' is already in use", dev)
		}
		t := s.startTask("dircreate", name, func() string {
			disk.Used = "mounted"
			disk.Mount = "/mnt/pve/" + name
			if q.bool("add_storage") {
				s.storages[name] = &Storage{ID: name, Type: "dir", Path: "/mnt/pve/" + name, Content: "rootdir,images", TotalBytes: disk.Size, Active: true, volumes: map[string]*Volume{}}
			}
			return "OK"
		})
		return t.UPID, nil
	}
	return nil, errf(501, "not implemented")
}

// Disks returns a copy of the node block devices.
func (s *Server) Disks() []Disk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Disk(nil), s.disks...)
}

// AddDisk adds a node block device.
func (s *Server) AddDisk(d Disk) {
	s.mu.Lock()
	s.disks = append(s.disks, d)
	s.mu.Unlock()
}

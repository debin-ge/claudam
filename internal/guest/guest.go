// Package guest holds what the agent puts into VMs (01 §14): the claudam-gw and
// claudam-ap binaries and the gateway's and access point's files, the template
// build recipes, the configuration ISO, and the work VM acceptance probe.
package guest

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
)

//go:embed files/gateway/*
var gatewayFS embed.FS

//go:embed files/access/*
var accessFS embed.FS

// assets/claudam-gw and assets/claudam-ap are built by `make claudam-gw claudam-ap` before
// claudam-agent (10 M4, M8-03); a placeholder keeps the embed valid for unit
// tests.
//
//go:embed assets/*
var assetsFS embed.FS

// ErrNoGW means the binary was built without `make claudam-gw`.
var ErrNoGW = errors.New("claudam-gw is not embedded in this build (run make agent)")

// GW returns the embedded claudam-gw binary (linux/amd64, static).
func GW() ([]byte, error) {
	b, err := assetsFS.ReadFile("assets/claudam-gw")
	if err != nil || len(b) < 1024 || !bytes.HasPrefix(b, []byte("\x7fELF")) {
		return nil, ErrNoGW
	}
	return b, nil
}

// ErrNoAP means the binary was built without `make claudam-ap`.
var ErrNoAP = errors.New("claudam-ap is not embedded in this build (run make agent)")

// AP returns the embedded claudam-ap binary (linux/amd64, static), installed
// into the access point template (04 §14.8, §14.9).
func AP() ([]byte, error) {
	b, err := assetsFS.ReadFile("assets/claudam-ap")
	if err != nil || len(b) < 1024 || !bytes.HasPrefix(b, []byte("\x7fELF")) {
		return nil, ErrNoAP
	}
	return b, nil
}

// File is one file carried on the build ISO's claudam/ directory of a gateway
// or access point template and installed by the recipe (04 §6.1, §8.3,
// §14.9).
type File struct {
	Name string // name under claudam/ on the ISO
	Dest string // where the recipe installs it
	Mode fs.FileMode
	Data []byte
}

// gatewayFiles maps the embedded files to their place in the gateway.
var gatewayFiles = []struct {
	name, dest string
	mode       fs.FileMode
}{
	{"sing-box.initd", "/etc/init.d/sing-box", 0o755},
	{"sing-box.confd", "/etc/conf.d/sing-box", 0o644},
	{"90-claudam-gw.conf", "/etc/sysctl.d/90-claudam-gw.conf", 0o644},
	{"91-claudam-gw-conntrack.conf", "/etc/sysctl.d/91-claudam-gw-conntrack.conf", 0o644},
	{"modules", "/etc/modules", 0o644},
	{"nftables.nft", "/etc/nftables.nft", 0o644},
	{"logrotate-sing-box", "/etc/logrotate.d/sing-box", 0o644},
	{"logrotate-15min", "/etc/periodic/15min/logrotate", 0o755},
	{"chrony.conf", "/etc/chrony/chrony.conf", 0o644},
	{"chronyd.confd", "/etc/conf.d/chronyd", 0o644},
}

// GatewayFiles returns the claudam/ directory of the gateway build ISO.
func GatewayFiles(gwTool []byte) ([]File, error) {
	out := []File{{Name: "claudam-gw", Dest: "/usr/local/sbin/claudam-gw", Mode: 0o755, Data: gwTool}}
	for _, f := range gatewayFiles {
		b, err := gatewayFS.ReadFile("files/gateway/" + f.name)
		if err != nil {
			return nil, err
		}
		out = append(out, File{Name: f.name, Dest: f.dest, Mode: f.mode, Data: b})
	}
	return out, nil
}

// accessFiles maps the files of the access point template (04 §14.9): the
// time-sync files and module list are the gateway's own bytes.
var accessFiles = []struct {
	fs         embed.FS
	dir        string
	name, dest string
	mode       fs.FileMode
}{
	{gatewayFS, "files/gateway/", "modules", "/etc/modules", 0o644},
	{gatewayFS, "files/gateway/", "chrony.conf", "/etc/chrony/chrony.conf", 0o644},
	{gatewayFS, "files/gateway/", "chronyd.confd", "/etc/conf.d/chronyd", 0o644},
	{accessFS, "files/access/", "nftables.nft", "/etc/nftables.nft", 0o644},
	{accessFS, "files/access/", "logrotate-claudam-ap", "/etc/logrotate.d/claudam-ap", 0o644},
	{gatewayFS, "files/gateway/", "logrotate-15min", "/etc/periodic/15min/logrotate", 0o755},
	{accessFS, "files/access/", "syslog.confd", "/etc/conf.d/syslog", 0o644},
}

// AccessFiles returns the claudam/ directory of the access point build ISO.
func AccessFiles(apTool []byte) ([]File, error) {
	out := []File{{Name: "claudam-ap", Dest: apapi.Bin, Mode: 0o755, Data: apTool}}
	for _, f := range accessFiles {
		b, err := f.fs.ReadFile(f.dir + f.name)
		if err != nil {
			return nil, err
		}
		out = append(out, File{Name: f.name, Dest: f.dest, Mode: f.mode, Data: b})
	}
	return out, nil
}

// Exit codes the recipe scripts use to name a failure (02 §7.3).
const (
	ExitArtifactChecksum = 42 // ArtifactChecksumMismatch
	ExitSelfTest         = 43 // SelfTestFailed
)

// Command is one guest command of a recipe: a script on stdin of
// /bin/sh -s, so nothing but "/bin/sh -s" shows on the command line the
// Guest Agent logs (04 §6.8).
type Command struct {
	Name    string
	Script  string
	Timeout time.Duration
}

// Argv is the command line of every recipe command.
var Argv = []string{"/bin/sh", "-s"}

// Recipe is one template build recipe (04 §8.4, §8.5).
type Recipe struct {
	Version int
	Role    string
	// Retired: templates of this version are still used and checked, but
	// never built again (the recipes from before the rename to claudam,
	// 08 rule 3.5). The fields are the current recipe's, which differs
	// only in the names inside the guest.
	Retired bool
	// Install runs in phase Installing (Installed condition).
	Install []Command
	// Seal runs in phase Sealing before the shutdown.
	Seal []Command
	// Packages prints "name-version" lines of the recorded packages.
	Packages Command
	// PackageNames are the packages recorded in the manifest.
	PackageNames []string
	// ResizeGiB, when non-zero, is the disk size after import.
	ResizeGiB int
	// CloudInitDisk adds PVE's cloud-init drive while sealing.
	CloudInitDisk bool
}

// SupportedRecipe reports whether this agent carries recipe version v of
// a role. Each role numbers its recipes from 1 (04 §14.9). The gateway's
// recipes 1 and 2 and the access point's recipe 1 are retired
// (Recipe.Retired).
func SupportedRecipe(role string, v int) bool {
	switch role {
	case resources.RoleGateway:
		return v >= gwapi.LegacyRecipeVersion && v <= gwapi.RecipeVersion
	case resources.RoleWork:
		return v == workRecipeVersion
	case resources.RoleAccess:
		return v == apapi.RecipeVersion || v == apapi.LegacyRecipeVersion
	}
	return false
}

// retired reports whether recipe version v of a role is no longer built.
func retired(role string, v int) bool {
	return (role == resources.RoleGateway && v < gwapi.RecipeVersion) ||
		(role == resources.RoleAccess && v == apapi.LegacyRecipeVersion)
}

// workRecipeVersion is the work template recipe (04 §8.5).
const workRecipeVersion = 1

const installTimeout = 300 * time.Second // 02 §9: each install command

var gatewayPackages = []string{"qemu-guest-agent", "nftables", "chrony", "logrotate", "ca-certificates"}

// sha256Hex takes "sha256:<hex>" and returns the hex.
func sha256Hex(checksum string) (string, error) {
	h, ok := strings.CutPrefix(checksum, "sha256:")
	if !ok || len(h) != 64 {
		return "", fmt.Errorf("sing-box checksum must be sha256:<64 hex>")
	}
	return h, nil
}

// Recipe returns the build recipe of a Template spec.
func RecipeFor(s *resources.TemplateSpec) (Recipe, error) {
	if !SupportedRecipe(s.Role, s.Recipe.Version) {
		return Recipe{}, fmt.Errorf("recipe version %d is not carried by this agent", s.Recipe.Version)
	}
	r, err := recipeFor(s)
	if err == nil && retired(s.Role, s.Recipe.Version) {
		r.Version, r.Retired = s.Recipe.Version, true
	}
	return r, err
}

func recipeFor(s *resources.TemplateSpec) (Recipe, error) {
	switch s.Role {
	case resources.RoleGateway:
		if s.Recipe.SingBox == nil {
			return Recipe{}, errors.New("a gateway recipe needs singBox")
		}
		return gatewayRecipe(s.Recipe.SingBox.URL, s.Recipe.SingBox.Checksum, s.Sizes.DiskGiB)
	case resources.RoleWork:
		return workRecipe(), nil
	case resources.RoleAccess:
		if s.Recipe.SingBox != nil {
			return Recipe{}, errors.New("an access point recipe takes no singBox")
		}
		return accessRecipe(s.Sizes.DiskGiB), nil
	}
	return Recipe{}, fmt.Errorf("unknown role %q", s.Role)
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// gatewayRecipe was run as is in the gateway lab (07 §4.4): the tarball
// has one top directory, the ISO is /dev/sr0, and the root filesystem sits
// on the whole disk and already spans it after the first boot, so the
// resize step finds nothing to do (were it needed, growpart fails on the
// whole-disk device and resize2fs alone grows it).
// On pve01 ptp_kvm loads and chronyd reads /dev/ptp0 once its
// seccomp level is 2 (07 §2.11); the lab has neither.
func gatewayRecipe(singBoxURL, singBoxChecksum string, diskGiB int64) (Recipe, error) {
	sum, err := sha256Hex(singBoxChecksum)
	if err != nil {
		return Recipe{}, err
	}
	install := []Command{
		resizeCommand(diskGiB),
		{Name: "packages", Timeout: installTimeout, Script: fmt.Sprintf(`set -eu
apk add --no-cache %s
cd /tmp
rm -rf sing-box.tgz sing-box-x
wget -q -O sing-box.tgz %s
echo %s | sha256sum -c - >/dev/null 2>&1 || { echo "sing-box checksum mismatch"; rm -f sing-box.tgz; exit %d; }
mkdir sing-box-x
tar -xzf sing-box.tgz -C sing-box-x
install -m 0755 sing-box-x/*/sing-box /usr/local/bin/sing-box
rm -rf sing-box.tgz sing-box-x
`, strings.Join(gatewayPackages, " "), shQuote(singBoxURL), shQuote(sum+"  sing-box.tgz"), ExitArtifactChecksum)},
		{Name: "files", Timeout: installTimeout, Script: gatewayFilesScript()},
		{Name: "selftest", Timeout: installTimeout, Script: fmt.Sprintf(`set -u
fail() { echo "self-test: $*"; exit %d; }
/usr/local/bin/sing-box version | head -n1 | grep -q 'version ' || fail "sing-box does not run"
nft -c -f /etc/nftables.nft || fail "initial rules rejected"
/usr/local/sbin/claudam-gw status >/dev/null || fail "claudam-gw status failed"
for m in af_packet nf_conntrack; do modprobe "$m" || fail "module $m"; done
# ptp_kvm only exists on KVM hosts; not fatal here (04 section 6.1: unverified).
modprobe ptp_kvm 2>/dev/null || true
exit 0
`, ExitSelfTest)},
	}
	seal := []Command{{Name: "cleanup", Timeout: installTimeout, Script: `set -u
# 04 section 8.4 step 9: no sshd, no DHCP client, no image init; loopback only.
for p in openssh openssh-server openssh-server-pam dropbear dhcpcd tiny-cloud tiny-cloud-alpine tiny-cloud-openrc tiny-cloud-network; do
	apk info -e "$p" >/dev/null 2>&1 && apk del --no-cache "$p" >/dev/null 2>&1
done
rm -rf /var/lib/cloud /etc/tiny-config /var/lib/tiny-cloud /etc/ssh/ssh_host_*
printf 'auto lo\niface lo inet loopback\n' > /etc/network/interfaces
: > /etc/resolv.conf
rm -rf /var/cache/apk/* /tmp/* /var/tmp/*
find /var/log -type f -exec truncate -s 0 {} + 2>/dev/null || true
: > /etc/machine-id
umount /mnt/claudam 2>/dev/null || true
sync
exit 0
`}}
	return Recipe{Version: gwapi.RecipeVersion, Role: resources.RoleGateway, Install: install, Seal: seal,
		Packages: Command{Name: "packages-list", Timeout: 60 * time.Second, Script: `apk list -I 2>/dev/null | awk '{print $1}'
echo "#sing-box $(/usr/local/bin/sing-box version 2>/dev/null | awk 'NR==1 {print $3}')"
echo "#claudam-gw $(/usr/local/sbin/claudam-gw version 2>/dev/null)"
`},
		PackageNames: gatewayPackages, ResizeGiB: int(diskGiB)}, nil
}

// resizeCommand grows the root filesystem of an Alpine template to the
// disk (04 §8.4 step 5, §14.9).
func resizeCommand(diskGiB int64) Command {
	return Command{Name: "resize", Timeout: installTimeout, Script: fmt.Sprintf(`set -eu
# 04 section 8.4 step 5: the root filesystem must span the %d GiB disk.
want=$(( %d * 1024 * 1024 * 9 / 10 ))
have=$(df -kP / | awk 'NR==2 {print $2}')
if [ "$have" -lt "$want" ]; then
	apk add --no-cache cloud-utils-growpart e2fsprogs-extra
	dev=$(awk '$2=="/" {print $1}' /proc/mounts)
	disk=$(echo "$dev" | sed 's/[0-9]*$//')
	part=$(echo "$dev" | sed 's/^.*[^0-9]//')
	growpart "$disk" "$part" || true
	resize2fs "$dev"
	have=$(df -kP / | awk 'NR==2 {print $2}')
	[ "$have" -ge "$want" ] || { echo "root filesystem is $have KiB"; exit %d; }
fi
`, diskGiB, diskGiB, ExitSelfTest)}
}

// gatewayFilesScript mounts the build ISO and installs claudam/ (04 §8.4 step 7).
func gatewayFilesScript() string {
	var b strings.Builder
	b.WriteString(`set -eu
mkdir -p /mnt/claudam
mountpoint -q /mnt/claudam 2>/dev/null || mount -t iso9660 -o ro /dev/sr0 /mnt/claudam
install -d -m 0700 /etc/claudam-gw /etc/sing-box
install -d -m 0755 /etc/chrony /etc/logrotate.d /etc/periodic/15min /usr/local/sbin
`)
	b.WriteString("install -m 0755 /mnt/claudam/claudam/claudam-gw /usr/local/sbin/claudam-gw\n")
	for _, f := range gatewayFiles {
		fmt.Fprintf(&b, "install -m %04o /mnt/claudam/claudam/%s %s\n", f.mode, f.name, f.dest)
	}
	b.WriteString(`for s in qemu-guest-agent nftables chronyd crond; do rc-update add "$s" default >/dev/null; done
rc-update del sing-box default >/dev/null 2>&1 || true
umount /mnt/claudam
exit 0
`)
	return b.String()
}

// accessPackages are installed by the access point recipe (04 §14.9).
var accessPackages = []string{"qemu-guest-agent", "openssh-server", "openssh-client", "nftables", "chrony", "logrotate"}

// accessManifestPackages are recorded in its manifest: openssh-client is
// a virtual package, provided by openssh-client-default (04 §14.9).
var accessManifestPackages = []string{"qemu-guest-agent", "openssh-server", "openssh-client-default", "nftables", "chrony", "logrotate"}

// accessRecipe builds the access point template (04 §14.9): the gateway's
// steps on the same Alpine image, with sshd and claudam-ap instead of sing-box
// and claudam-gw. Until claudam-ap is applied the template listens on nothing.
func accessRecipe(diskGiB int64) Recipe {
	install := []Command{
		resizeCommand(diskGiB),
		{Name: "packages", Timeout: installTimeout, Script: fmt.Sprintf(`set -eu
# 04 section 14.9: only the sshd without PAM (07 section 6.5 A2). The PAM
# build is /usr/sbin/sshd.pam and nothing else needs it.
if apk info -e openssh-server-pam >/dev/null 2>&1; then
	apk del --no-cache openssh-server-pam
fi
# 04 section 14.9: --upgrade lifts these packages and what they pull in;
# then every openssh package the image carries goes to the repository's
# version too (sshd faces the internet). Other installed packages stay.
apk add --no-cache --upgrade %s
apk upgrade --no-cache $(apk info 2>/dev/null | grep '^openssh')
`, strings.Join(accessPackages, " "))},
		{Name: "files", Timeout: installTimeout, Script: accessFilesScript()},
		{Name: "selftest", Timeout: installTimeout, Script: accessSelfTest()},
	}
	seal := []Command{{Name: "cleanup", Timeout: installTimeout, Script: `set -u
# 04 section 14.9: sshd and the ssh client stay, but not the image's sshd
# configuration, its host keys or its place in a runlevel; no DHCP client,
# no image init; loopback only.
for p in dropbear dhcpcd tiny-cloud tiny-cloud-alpine tiny-cloud-openrc tiny-cloud-network; do
	apk info -e "$p" >/dev/null 2>&1 && apk del --no-cache "$p" >/dev/null 2>&1
done
for l in sysinit boot default shutdown; do rc-update del sshd "$l" >/dev/null 2>&1; done
rm -rf /var/lib/cloud /etc/tiny-config /var/lib/tiny-cloud /etc/ssh/ssh_host_* /etc/ssh/sshd_config /etc/ssh/sshd_config.d
printf 'auto lo\niface lo inet loopback\n' > /etc/network/interfaces
: > /etc/resolv.conf
rm -rf /var/cache/apk/* /tmp/* /var/tmp/*
find /var/log -type f -exec truncate -s 0 {} + 2>/dev/null || true
: > /etc/machine-id
umount /mnt/claudam 2>/dev/null || true
sync
exit 0
`}}
	return Recipe{Version: apapi.RecipeVersion, Role: resources.RoleAccess, Install: install, Seal: seal,
		Packages: Command{Name: "packages-list", Timeout: 60 * time.Second, Script: `apk list -I 2>/dev/null | awk '{print $1}'
echo "#claudam-ap $(` + apapi.Bin + ` version 2>/dev/null)"
`},
		PackageNames: accessManifestPackages, ResizeGiB: int(diskGiB)}
}

// accessFilesScript installs claudam/ of the access point build ISO and sets
// the runlevels (04 §14.9). /etc/claudam-ap is 0755: claudam-ap connect runs as the
// tenant account and reads relay/ and known/ under it.
func accessFilesScript() string {
	var b strings.Builder
	b.WriteString(`set -eu
mkdir -p /mnt/claudam
mountpoint -q /mnt/claudam 2>/dev/null || mount -t iso9660 -o ro /dev/sr0 /mnt/claudam
install -d -m 0755 /usr/local/sbin /etc/chrony /etc/logrotate.d /etc/periodic/15min /etc/claudam-ap
`)
	fmt.Fprintf(&b, "install -m 0755 /mnt/claudam/claudam/claudam-ap %s\n", apapi.Bin)
	for _, f := range accessFiles {
		fmt.Fprintf(&b, "install -m %04o /mnt/claudam/claudam/%s %s\n", f.mode, f.name, f.dest)
	}
	fmt.Fprintf(&b, "grep -q '^%s:' /etc/group || addgroup -S %s\n", apapi.TenantGroup, apapi.TenantGroup)
	b.WriteString(`for s in qemu-guest-agent nftables chronyd crond; do rc-update add "$s" default >/dev/null; done
rc-update add syslog boot >/dev/null
# Each group's sshd is its own service, made by claudam-ap account put.
for l in sysinit boot default shutdown; do rc-update del sshd "$l" >/dev/null 2>&1 || true; done
umount /mnt/claudam
exit 0
`)
	return b.String()
}

// The access point self-test checks claudam-ap's own sshd configuration with a
// throwaway host key that never leaves the build VM (04 §14.9).
const (
	selfTestDir     = "/run/claudam-ap-selftest"
	selfTestCommon  = "CCAP_SELFTEST_COMMON"
	selfTestGroup   = "CCAP_SELFTEST_GROUP"
	selfTestAccount = "claudam-ap-selftest"
)

func accessSelfTest() string {
	var b strings.Builder
	fmt.Fprintf(&b, `set -u
d=%s
fail() { echo "self-test: $*"; rm -rf "$d"; exit %d; }
v=$(%s version) && [ -n "$v" ] || fail "claudam-ap version failed"
st=$(%s status) || fail "claudam-ap status failed"
case "$st" in *'"configDigest":null'*) ;; *) fail "claudam-ap status reports a configuration" ;; esac
grep -q '^%s:' /etc/group || fail "no group %s"
rm -rf "$d"
mkdir -m 0700 "$d" || fail "cannot make $d"
ssh-keygen -q -t ed25519 -N '' -C '' -f "$d/hostkey" >/dev/null || fail "ssh-keygen failed"
cat > "$d/common.conf" <<'%s'
`, selfTestDir, ExitSelfTest, apapi.Bin, apapi.Bin, apapi.TenantGroup, apapi.TenantGroup, selfTestCommon)
	b.Write(apapi.SSHDCommonConf())
	fmt.Fprintf(&b, "%s\ncat > \"$d/sshd.conf\" <<'%s'\n", selfTestCommon, selfTestGroup)
	b.Write(apapi.SSHDGroupConf(selfTestDir+"/common.conf", "127.0.0.1:20000", selfTestDir+"/hostkey", selfTestAccount, selfTestDir+"/sshd.pid"))
	b.WriteString(selfTestGroup + "\n")
	b.WriteString(`/usr/sbin/sshd -t -f "$d/sshd.conf" || fail "sshd -t rejected the configuration claudam-ap writes"
rm -rf "$d"
nft -c -f /etc/nftables.nft || fail "initial rules rejected"
[ -x /usr/bin/ssh ] || fail "no ssh client"
apk info -e openssh-server-pam >/dev/null 2>&1 && fail "openssh-server-pam is installed"
for f in /etc/runlevels/*/sshd; do
	if [ -e "$f" ] || [ -L "$f" ]; then fail "sshd is in a runlevel: $f"; fi
done
# ptp_kvm only exists on KVM hosts; not fatal here (04 section 6.1: unverified).
modprobe ptp_kvm 2>/dev/null || true
exit 0
`)
	return b.String()
}

func workRecipe() Recipe {
	install := []Command{
		{Name: "cloud-init", Timeout: 300 * time.Second, Script: `set -u
cloud-init status --wait >/dev/null
rc=$?
[ "$rc" -eq 0 ] || { echo "cloud-init status $rc"; exit 1; }
st=$(systemctl is-enabled qemu-guest-agent 2>/dev/null || true)
case "$st" in enabled|static|indirect|alias) ;; *) echo "qemu-guest-agent is $st"; exit 43 ;; esac
exit 0
`},
	}
	seal := []Command{{Name: "cleanup", Timeout: installTimeout, Script: `set -u
# 04 section 8.5 step 6.
cloud-init clean --logs --seed
rm -f /etc/ssh/ssh_host_*
truncate -s 0 /etc/machine-id
rm -f /var/lib/dbus/machine-id
rm -f /etc/netplan/50-cloud-init.yaml
apt-get clean
rm -rf /tmp/* /var/tmp/*
fstrim -av >/dev/null 2>&1 || true
sync
exit 0
`}}
	return Recipe{Version: workRecipeVersion, Role: resources.RoleWork, Install: install, Seal: seal,
		Packages:     Command{Name: "packages-list", Timeout: 60 * time.Second, Script: "dpkg-query -W -f='${Package}-${Version}\\n' qemu-guest-agent\n"},
		PackageNames: []string{"qemu-guest-agent"}, CloudInitDisk: true}
}

// PickPackages keeps the "name-version" lines of the recipe's packages.
func PickPackages(out string, names []string) []string {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		for _, n := range names {
			rest, ok := strings.CutPrefix(l, n+"-")
			if ok && rest != "" && rest[0] >= '0' && rest[0] <= '9' {
				keep = append(keep, l)
			}
		}
	}
	return keep
}

// Inventory is what the packages command reports (04 §8.6).
type Inventory struct {
	Packages        []string
	SingBox, GW, AP string
}

// ParseInventory reads the packages command's output: the recipe's
// packages as "name-version" lines, and "#sing-box <v>" / "#claudam-gw <v>" /
// "#claudam-ap <v>" (04 §8.6, §14.9).
// Versions are bounded and must be printable tokens.
func ParseInventory(out string, names []string) Inventory {
	inv := Inventory{Packages: PickPackages(out, names)}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), " ")
		if !ok || !versionRE.MatchString(v) {
			continue
		}
		switch k {
		case "#sing-box":
			inv.SingBox = v
		case "#claudam-gw":
			inv.GW = v
		case "#claudam-ap":
			inv.AP = v
		}
	}
	return inv
}

var versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+~_-]{0,63}$`)

// ISOName is the build ISO's file name on local (04 §4.4), in the host's
// naming family (08 rule 3.5).
func ISOName(n core.Names, vmid int) string { return fmt.Sprintf("%s-tpl-%d.iso", n.Prefix(), vmid) }

// BuildMAC is the build VM's MAC address, fixed so the work image's
// network-config (version 1) can name the interface by MAC. It lies in
// PVE's own prefix BC:24:11.
func BuildMAC(vmid int) string {
	return fmt.Sprintf("BC:24:11:%02X:%02X:%02X", (vmid>>16)&0xff, (vmid>>8)&0xff, vmid&0xff)
}

// BuildISOFiles returns the files of the configuration ISO (04 §8.3).
// buildAddress is a CIDR on gwout; gateway its .1. bin is claudam-gw for a
// gateway template, claudam-ap for an access point template, unused for work.
func BuildISOFiles(role string, vmid int, buildAddress, gateway string, bin []byte) ([]ISOFile, error) {
	mac := BuildMAC(vmid)
	host := fmt.Sprintf("claudam-tpl-%d", vmid)
	files := []ISOFile{{Path: "meta-data", Data: []byte(fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", host, host))}}
	addr, mask, err := splitCIDR(buildAddress)
	if err != nil {
		return nil, err
	}
	switch role {
	case resources.RoleGateway, resources.RoleAccess:
		// The access point is built like the gateway (04 §14.9).
		files = append(files, ISOFile{Path: "user-data", Data: []byte(fmt.Sprintf(`#!/bin/sh
# Build-time network and Guest Agent (04 section 8.4 step 4). Removed by the
# cleanup step before the template is sealed.
ip link set eth0 up
ip addr add %s dev eth0
ip route replace default via %s
printf 'nameserver 1.1.1.1\nnameserver 8.8.8.8\n' > /etc/resolv.conf
apk add --no-cache qemu-guest-agent
rc-update add qemu-guest-agent default
rc-service qemu-guest-agent start
`, buildAddress, gateway))})
		gf, err := GatewayFiles(bin)
		if role == resources.RoleAccess {
			gf, err = AccessFiles(bin)
		}
		if err != nil {
			return nil, err
		}
		for _, f := range gf {
			files = append(files, ISOFile{Path: "claudam/" + f.Name, Data: f.Data})
		}
	case resources.RoleWork:
		files = append(files,
			ISOFile{Path: "user-data", Data: []byte(`#cloud-config
package_update: true
packages: [qemu-guest-agent]
runcmd:
  - [systemctl, enable, --now, qemu-guest-agent]
`)},
			ISOFile{Path: "network-config", Data: []byte(fmt.Sprintf(`version: 1
config:
  - type: physical
    name: eth0
    mac_address: "%s"
    subnets:
      - type: static
        address: %s
        netmask: %s
        gateway: %s
        dns_nameservers: [1.1.1.1, 8.8.8.8]
`, strings.ToLower(mac), addr, mask, gateway))})
	default:
		return nil, fmt.Errorf("unknown role %q", role)
	}
	return files, nil
}

//go:embed files/work-probe.sh
var workProbe string

// WorkProbeParams are the values the agent puts above the probe script.
type WorkProbeParams struct {
	ExpectIP  string // the tenant's egress IP
	GwoutGW   string // 10.200.<host>.1
	PlatGW    string // 10.221.<host>.1
	RelayPort int
	// PingAllowed: the gateway lets ping out (recipe 3, 08 rule 5.19), so
	// pingAllowed is checked instead of pingBlocked.
	PingAllowed bool
}

// MaxWorkProbe bounds the script with its parameters (04 §7.3).
const MaxWorkProbe = 16 * 1024

// WorkProbe returns the acceptance probe with its parameters filled in.
// Every parameter is an address or a port, validated here.
func WorkProbe(p WorkProbeParams) ([]byte, error) {
	for _, a := range []string{p.ExpectIP, p.GwoutGW, p.PlatGW} {
		if ip, err := netip.ParseAddr(a); err != nil || !ip.Is4() {
			return nil, fmt.Errorf("work probe: %q is not an IPv4 address", a)
		}
	}
	if p.RelayPort < 1 || p.RelayPort > 65535 {
		return nil, fmt.Errorf("work probe: bad relay port")
	}
	ping := 0
	if p.PingAllowed {
		ping = 1
	}
	s := fmt.Sprintf("#!/bin/sh\nEXPECT_IP=%s\nGWOUT_GW=%s\nPLAT_GW=%s\nRELAY_PORT=%d\nPING_ALLOWED=%d\n", p.ExpectIP, p.GwoutGW, p.PlatGW, p.RelayPort, ping) + workProbe
	if len(s) > MaxWorkProbe {
		return nil, fmt.Errorf("work probe is %d bytes, over %d", len(s), MaxWorkProbe)
	}
	return []byte(s), nil
}

// WorkProbeResult is the probe's output, parsed as untrusted data
// (04 §7.4): only these fields, strings bounded by the parser.
type WorkProbeResult struct {
	Schema      int                       `json:"schema"`
	OK          bool                      `json:"ok"`
	Checks      map[string]WorkProbeCheck `json:"checks"`
	SSHHostKeys []WorkProbeKey            `json:"sshHostKeys"`
	// Required are the checks that had to pass (WorkProbeChecks), set by
	// ParseWorkProbe.
	Required []string `json:"-"`
}

type WorkProbeCheck struct {
	OK        bool     `json:"ok"`
	IPs       []string `json:"ips,omitempty"`
	Reachable []string `json:"reachable,omitempty"`
}

type WorkProbeKey struct {
	Type        string `json:"type"`
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
}

// WorkProbeChecks are the checks that must all pass (04 §7.3): ping must
// get through when the gateway lets it out, and must not otherwise.
func WorkProbeChecks(pingAllowed bool) []string {
	ping := "pingBlocked"
	if pingAllowed {
		ping = "pingAllowed"
	}
	return []string{"httpByIP", "httpsByName", "dnsReal", "aaaaEmpty", "udp", ping, "privateBlocked", "sshd"}
}

// ParseWorkProbe parses the probe output (at most 64 KiB) and decides:
// every check of WorkProbeChecks(pingAllowed) true and an ed25519 host key
// present.
func ParseWorkProbe(out []byte, pingAllowed bool) (WorkProbeResult, bool, error) {
	var r WorkProbeResult
	if len(out) > 64*1024 {
		return r, false, fmt.Errorf("probe output too large")
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return r, false, fmt.Errorf("probe output is not JSON")
	}
	if r.Schema != 1 {
		return r, false, fmt.Errorf("probe output schema %d", r.Schema)
	}
	ok := true
	r.Required = WorkProbeChecks(pingAllowed)
	for _, c := range r.Required {
		ok = ok && r.Checks[c].OK
	}
	var keys []WorkProbeKey
	ed := false
	for _, k := range r.SSHHostKeys {
		if len(k.Type) > 32 || len(k.Key) > 1024 || len(k.Fingerprint) > 128 {
			return r, false, fmt.Errorf("probe host key too long")
		}
		ed = ed || k.Type == "ssh-ed25519"
		keys = append(keys, k)
	}
	r.SSHHostKeys = keys
	return r, ok && ed, nil
}

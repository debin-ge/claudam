package resources

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const SecretMeridianKey = "MeridianKey"
const MeridianInstallMark = "# claudam:meridian-key-v1"
const MeridianVerify = "command -v meridian && command -v claude && systemctl is-active --quiet meridian.service"

// This is also the immutable template of migration 21.
//
//go:embed meridian-v21.sh
var meridianScript string

func MeridianInstaller(port int) string {
	if port == 0 {
		return meridianScript
	}
	return strings.ReplaceAll(meridianScript, "@SERVICE_PORT@", strconv.Itoa(port))
}

// OriginName identifies one issuance for one exact destination. Both
// ends check it independently, including after restore or takeover.
func (m MeridianSpec) OriginName(id, gateway string, incarnation int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d/%d/%d/%s", id, gateway, incarnation, m.Port, m.Key.Version, m.Issue)))
	return "m-" + hex.EncodeToString(sum[:24]) + ".origin.invalid"
}

type MeridianKeyData struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	CA         string `json:"ca"`
	Cert       string `json:"cert"`
	PrivateKey string `json:"privateKey"`
}

var meridianHex = regexp.MustCompile("^[0-9a-f]{64}$")
var meridianIssue = regexp.MustCompile("^[0-9a-f]{32}$")
var originName = regexp.MustCompile("^m-[0-9a-f]{48}[.]origin[.]invalid$")

func (d MeridianKeyData) Valid() bool {
	return meridianHex.MatchString(d.Key) && originName.MatchString(d.Name) && d.CA != ""
}
func (d MeridianKeyData) ValidDelivery() bool {
	if !d.Valid() {
		return false
	}
	pair, err := tls.X509KeyPair([]byte(d.Cert), []byte(d.PrivateKey))
	if err != nil || len(pair.Certificate) != 1 {
		return false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return false
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(d.CA)) {
		return false
	}
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: d.Name})
	return err == nil
}
func (d MeridianKeyData) String() string   { return "[MeridianKey]" }
func (d MeridianKeyData) GoString() string { return d.String() }

func NeedsMeridianKey(items []SoftwareItem) bool {
	for _, it := range items {
		if it.Name == "meridian" && strings.Contains(it.Script, MeridianInstallMark) {
			return true
		}
	}
	return false
}

// Only the exact built-in script performs the required TLS and authentication probes.
func MeridianItem(items []SoftwareItem, port int) (SoftwareItem, bool) {
	for _, it := range items {
		if it.Name == "meridian" && it.Verify == MeridianVerify && it.Script == MeridianInstaller(port) {
			return it, true
		}
	}
	return SoftwareItem{}, false
}

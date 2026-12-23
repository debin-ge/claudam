package core

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Work VM ports open to the outside (08 rule 5.20, 02 §4.4). What may be
// opened and how a port's public name is built and taken apart is decided
// here and nowhere else.
const (
	MinServicePort  = 1024
	MaxServicePort  = 65535
	MaxServicePorts = 8
	// GatewayServicePort is the gateway's own inbound that every open port
	// is redirected to (04 §6.1).
	GatewayServicePort = 7892
)

// gatewayPorts are the ports the gateway itself listens on. A packet to one
// of them must never be taken for a service (invariant 15). 7892 is not one
// of them: it is only reached by redirection, so opening the work VM's port
// 7892 works like any other.
var gatewayPorts = []int{1080, RelayPort, 5353, 7890, 7891}

// CheckServicePorts applies invariant 15 to a list of ports, in any order.
// It returns the index of the first port that may not be opened and why; an
// empty reason means all of them may be.
func CheckServicePorts(ports []int) (int, string) {
	for i, p := range ports {
		switch {
		case i >= MaxServicePorts:
			return i, fmt.Sprintf("at most %d ports may be open", MaxServicePorts)
		case p < MinServicePort || p > MaxServicePort:
			return i, fmt.Sprintf("port must be between %d and %d", MinServicePort, MaxServicePort)
		case slices.Contains(gatewayPorts, p):
			return i, fmt.Sprintf("port %d is used by the gateway itself", p)
		case slices.Contains(ports[:i], p):
			return i, fmt.Sprintf("port %d is listed twice", p)
		}
	}
	return 0, ""
}

// ServiceHost is the public name of a tenant's port:
// <id in lower case><port>.<domain>.
func ServiceHost(id string, port int, domain string) string {
	return IDKey(id) + strconv.Itoa(port) + "." + domain
}

// serviceLabelRe: ids are unique by their lower-case form (IDKey), and
// lower-casing IDAlphabet gives 2-9 and a-z without o. The port has no
// leading zero, so a name has one reading only.
var serviceLabelRe = regexp.MustCompile(`^([2-9a-np-z]{6})([1-9][0-9]{3,4})$`)

// ParseServiceHost takes a service name apart into the tenant's IDKey and
// the port. host is what a client sent: any case, with or without a port
// number. Anything that is not exactly a name ServiceHost could have built
// under domain is not a service name.
func ParseServiceHost(host, domain string) (idKey string, port int, ok bool) {
	if h, p, found := strings.Cut(host, ":"); found {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return "", 0, false
		}
		host = h
	}
	// Only ASCII: ToLower also folds a few other letters into it.
	if strings.IndexFunc(host, func(r rune) bool { return r >= 0x80 }) >= 0 {
		return "", 0, false
	}
	label, rest, found := strings.Cut(strings.ToLower(host), ".")
	if !found || domain == "" || rest != domain {
		return "", 0, false
	}
	m := serviceLabelRe.FindStringSubmatch(label)
	if m == nil {
		return "", 0, false
	}
	port, err := strconv.Atoi(m[2])
	if err != nil || port < MinServicePort || port > MaxServicePort {
		return "", 0, false
	}
	return m[1], port, true
}

package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net/netip"
	"strings"
)

// Minimal DNS messages for the self-check: one question, A or AAAA.

const (
	typeA    = 1
	typeAAAA = 28
)

func dnsQuery(name string, qtype uint16) ([]byte, uint16, error) {
	var idb [2]byte
	_, _ = rand.Read(idb[:])
	id := binary.BigEndian.Uint16(idb[:])
	b := binary.BigEndian.AppendUint16(nil, id)
	b = append(b, 0x01, 0x00) // RD
	b = append(b, 0, 1, 0, 0, 0, 0, 0, 0)
	for _, l := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if l == "" || len(l) > 63 {
			return nil, 0, errors.New("bad name")
		}
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, qtype)
	b = binary.BigEndian.AppendUint16(b, 1)
	return b, id, nil
}

type dnsAnswer struct {
	rcode int
	addrs []netip.Addr // A and AAAA records
	count int          // answer records of the asked type
}

func skipName(b []byte, off int) (int, error) {
	for off < len(b) {
		l := int(b[off])
		switch {
		case l == 0:
			return off + 1, nil
		case l&0xC0 == 0xC0:
			return off + 2, nil
		default:
			off += 1 + l
		}
	}
	return 0, errors.New("truncated name")
}

func dnsParse(b []byte, id, qtype uint16) (dnsAnswer, error) {
	var a dnsAnswer
	if len(b) < 12 {
		return a, errors.New("short DNS reply")
	}
	if binary.BigEndian.Uint16(b) != id || b[2]&0x80 == 0 {
		return a, errors.New("not the reply to our query")
	}
	a.rcode = int(b[3] & 0x0F)
	qd, an := int(binary.BigEndian.Uint16(b[4:])), int(binary.BigEndian.Uint16(b[6:]))
	off := 12
	var err error
	for i := 0; i < qd; i++ {
		if off, err = skipName(b, off); err != nil {
			return a, err
		}
		off += 4
	}
	for i := 0; i < an; i++ {
		if off, err = skipName(b, off); err != nil {
			return a, err
		}
		if off+10 > len(b) {
			return a, errors.New("truncated answer")
		}
		typ := binary.BigEndian.Uint16(b[off:])
		rdlen := int(binary.BigEndian.Uint16(b[off+8:]))
		off += 10
		if off+rdlen > len(b) {
			return a, errors.New("truncated answer")
		}
		rd := b[off : off+rdlen]
		off += rdlen
		if typ != qtype {
			continue
		}
		a.count++
		switch {
		case typ == typeA && rdlen == 4:
			a.addrs = append(a.addrs, netip.AddrFrom4([4]byte(rd)))
		case typ == typeAAAA && rdlen == 16:
			a.addrs = append(a.addrs, netip.AddrFrom16([16]byte(rd)))
		}
	}
	return a, nil
}

// fakeIPRange is where FakeIP setups hand out addresses (198.18.0.0/15).
var fakeIPRange = netip.MustParsePrefix("198.18.0.0/15")

// isPublic reports whether an answer is a real public address.
func isPublic(a netip.Addr) bool {
	return a.Is4() && a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLoopback() && !fakeIPRange.Contains(a) &&
		!netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}

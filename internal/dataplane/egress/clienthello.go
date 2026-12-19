// Package egress implements the protocol detection used to authorize outbound
// connections: reading the server name from TLS ClientHello messages and
// recovering the original destination of redirected connections.
package egress

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	recordTypeHandshake   = 0x16
	handshakeClientHello  = 0x01
	extensionServerName   = 0x0000
	serverNameTypeHost    = 0x00
	recordHeaderLength    = 5
	maxPlaintextRecordLen = 1 << 14
)

// ErrNotTLS is returned when a connection does not start with a TLS handshake.
var ErrNotTLS = errors.New("connection does not start with a TLS handshake")

// ReadClientHello reads the first TLS record from r and returns the bytes that
// were read, so that they can be forwarded unchanged, together with the server
// name from the Server Name Indication extension. The server name is empty if
// the ClientHello has no such extension.
func ReadClientHello(r io.Reader) (consumed []byte, serverName string, err error) {
	header := make([]byte, recordHeaderLength)
	if _, err := io.ReadFull(r, header); err != nil {
		return header, "", err
	}
	if header[0] != recordTypeHandshake || header[1] != 0x03 {
		return header, "", ErrNotTLS
	}
	length := int(binary.BigEndian.Uint16(header[3:5]))
	if length == 0 || length > maxPlaintextRecordLen {
		return header, "", fmt.Errorf("invalid TLS record length %d", length)
	}
	record := make([]byte, recordHeaderLength+length)
	copy(record, header)
	if _, err := io.ReadFull(r, record[recordHeaderLength:]); err != nil {
		return record, "", err
	}
	name, err := serverNameFromHandshake(record[recordHeaderLength:])
	return record, name, err
}

// serverNameFromHandshake parses a ClientHello handshake message. A ClientHello
// fragmented over several records is reported as an error.
func serverNameFromHandshake(msg []byte) (string, error) {
	p := parser{b: msg}
	if p.u8() != handshakeClientHello {
		return "", errors.New("first handshake message is not a ClientHello")
	}
	if n := p.u24(); n > len(p.b) {
		return "", errors.New("ClientHello is fragmented across TLS records")
	}
	p.skip(2 + 32)  // legacy_version, random
	p.skip(p.u8())  // legacy_session_id
	p.skip(p.u16()) // cipher_suites
	p.skip(p.u8())  // legacy_compression_methods
	if p.err != nil {
		return "", errors.New("malformed ClientHello")
	}
	if len(p.b) == 0 { // no extensions
		return "", nil
	}
	exts := parser{b: p.bytes(p.u16())}
	for len(exts.b) > 0 && exts.err == nil {
		typ := exts.u16()
		data := parser{b: exts.bytes(exts.u16())}
		if typ != extensionServerName {
			continue
		}
		list := parser{b: data.bytes(data.u16())}
		for len(list.b) > 0 && list.err == nil {
			nameType := list.u8()
			name := list.bytes(list.u16())
			if nameType == serverNameTypeHost && list.err == nil {
				return string(name), nil
			}
		}
		return "", errors.New("malformed server_name extension")
	}
	if exts.err != nil || p.err != nil {
		return "", errors.New("malformed ClientHello")
	}
	return "", nil
}

// parser reads big-endian fields and records the first out-of-bounds read.
type parser struct {
	b   []byte
	err error
}

func (p *parser) take(n int) []byte {
	if p.err != nil || n < 0 || n > len(p.b) {
		p.err = io.ErrUnexpectedEOF
		return nil
	}
	v := p.b[:n]
	p.b = p.b[n:]
	return v
}

func (p *parser) skip(n int)         { p.take(n) }
func (p *parser) bytes(n int) []byte { return p.take(n) }
func (p *parser) u8() int            { return p.uint(1) }
func (p *parser) u16() int           { return p.uint(2) }
func (p *parser) u24() int           { return p.uint(3) }
func (p *parser) uint(width int) int {
	v := p.take(width)
	n := 0
	for _, b := range v {
		n = n<<8 | int(b)
	}
	return n
}

// LooksLikeHTTP reports whether the first bytes of a connection look like an
// HTTP/1.x request line.
func LooksLikeHTTP(prefix []byte) bool {
	for _, m := range []string{"GET ", "POST ", "PUT ", "PATCH ", "DELETE ", "HEAD ", "OPTIONS ", "CONNECT ", "TRACE "} {
		n := min(len(prefix), len(m))
		if n > 0 && string(prefix[:n]) == m[:n] {
			return n == len(m) || n == len(prefix)
		}
	}
	return false
}

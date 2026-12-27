package store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"syscall"
)

// reason says why a connection to the database failed, without what the
// error's own text shows: the user and the database.
func reason(err error) string {
	var cert *tls.CertificateVerificationError
	var name x509.HostnameError
	var dns *net.DNSError
	var timeout net.Error
	switch {
	case errors.As(err, &name):
		return "the server's certificate is for another name than the one in the URL"
	case errors.As(err, &cert):
		return "the server's certificate isn't trusted; for a private CA, add sslrootcert to the URL"
	case strings.Contains(err.Error(), "server refused TLS connection"):
		return "the server doesn't use TLS; turn it on there, or change sslmode in the URL"
	case errors.As(err, &dns):
		return "the server's name can't be found"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the server refuses the connection"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "the server doesn't answer"
	}
	return "can't connect"
}

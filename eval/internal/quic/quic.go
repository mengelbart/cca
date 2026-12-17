// Package quic provides a quic-go server and client for simulations.
package quic

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"time"

	quicgo "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlog"
)

const alpn = "simtest"

// RunServer accepts one connection and one stream on conn, discards the
// received data until the peer cancels the stream and closes the connection.
// It returns the number of bytes received.
func RunServer(ctx context.Context, conn net.PacketConn) (int64, error) {
	tlsConf, err := GenerateTLSConfig(alpn)
	if err != nil {
		return 0, err
	}
	tr := quicgo.Transport{Conn: conn}
	defer func() { _ = tr.Close() }()
	listener, err := tr.Listen(tlsConf, &quicgo.Config{Tracer: qlog.DefaultConnectionTracer})
	if err != nil {
		return 0, err
	}
	defer func() { _ = listener.Close() }()
	c, err := listener.Accept(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.CloseWithError(0, "bye") }()
	stream, err := c.AcceptStream(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = stream.Close() }()
	n, err := io.Copy(io.Discard, stream)
	var streamErr *quicgo.StreamError
	if errors.As(err, &streamErr) && streamErr.Remote && streamErr.ErrorCode == 0 {
		return n, nil
	}
	return n, err
}

// RunClient connects to remote over conn, opens a stream and sends data for
// duration d. It then cancels the stream and waits for the server to close the
// connection.
func RunClient(ctx context.Context, conn net.PacketConn, remote net.Addr, d time.Duration) error {
	tr := quicgo.Transport{Conn: conn}
	defer func() { _ = tr.Close() }()
	c, err := tr.Dial(
		ctx,
		remote,
		&tls.Config{InsecureSkipVerify: true, NextProtos: []string{alpn}},
		&quicgo.Config{Tracer: qlog.DefaultConnectionTracer},
	)
	if err != nil {
		return err
	}
	defer func() { _ = c.CloseWithError(0, "bye") }()
	stream, err := c.OpenStream()
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()

	buf := make([]byte, 16_384)
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if _, err := stream.Write(buf); err != nil {
			return err
		}
	}
	stream.CancelWrite(0)
	select {
	case <-c.Context().Done():
	case <-ctx.Done():
	}
	return nil
}

// GenerateTLSConfig returns a server TLS config with a self-signed ed25519
// certificate that offers alpn.
func GenerateTLSConfig(alpn string) (*tls.Config, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	template := x509.Certificate{SerialNumber: big.NewInt(1)}
	certDER, err := x509.CreateCertificate(rand.Reader, &template, &template, priv.Public(), priv)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{certDER},
			PrivateKey:  priv,
		}},
		NextProtos: []string{alpn},
	}, nil
}

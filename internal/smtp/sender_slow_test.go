package smtp

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// throttledReader lets the fake server consume DATA slowly (simulating a
// weak uplink) or stop consuming entirely after stallAfter bytes (a dead
// connection mid-upload).
type throttledReader struct {
	r          io.Reader
	chunk      int
	delay      time.Duration
	read       int
	stallAfter int // 0 = never stall
}

func (t *throttledReader) Read(p []byte) (int, error) {
	if t.stallAfter > 0 && t.read >= t.stallAfter {
		time.Sleep(time.Hour) // never returns within the test
	}
	if len(p) > t.chunk {
		p = p[:t.chunk]
	}
	time.Sleep(t.delay)
	n, err := t.r.Read(p)
	t.read += n
	return n, err
}

func selfSignedTLS(t *testing.T) *tls.Config {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "slow-smtp"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}}
}

// startSlowSMTP runs an implicit-TLS SMTP server on loopback whose DATA
// phase reads through a throttledReader. The received message (dot-unstuffed)
// is sent on the returned channel once the final "." arrives.
func startSlowSMTP(t *testing.T, chunk int, delay time.Duration, stallAfter int) (host, port string, got <-chan []byte) {
	t.Helper()
	tlsCfg := selfSignedTLS(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan []byte, 1)
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { raw.Close() })
			// Small receive buffer so the client's writes block on real
			// progress instead of vanishing into loopback buffers.
			if tc, ok := raw.(*net.TCPConn); ok {
				_ = tc.SetReadBuffer(16 * 1024)
			}
			go func(raw net.Conn) {
				conn := tls.Server(raw, tlsCfg)
				if err := conn.Handshake(); err != nil {
					return // first strict attempt fails on the self-signed cert; client retries insecure
				}
				tr := &throttledReader{r: conn, chunk: chunk, delay: delay, stallAfter: stallAfter}
				br := bufio.NewReaderSize(tr, chunk)
				write := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
				write("220 slow ESMTP")
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					upper := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
						_, _ = io.WriteString(conn, "250-slow\r\n250 AUTH PLAIN\r\n")
					case strings.HasPrefix(upper, "AUTH"):
						write("235 ok")
					case upper == "DATA":
						write("354 go")
						var b bytes.Buffer
						for {
							dl, err := br.ReadString('\n')
							if err != nil {
								return
							}
							trimmed := strings.TrimRight(dl, "\r\n")
							if trimmed == "." {
								break
							}
							if strings.HasPrefix(trimmed, "..") {
								trimmed = trimmed[1:]
							}
							b.WriteString(trimmed + "\r\n")
						}
						out <- b.Bytes()
						write("250 accepted")
					case upper == "QUIT":
						write("221 bye")
						return
					default:
						write("250 ok")
					}
				}
			}(raw)
		}
	}()
	h, p, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return h, p, out
}

// bigMessage builds a ~size-byte message of 76-char base64-like lines (like
// an encoded attachment).
func bigMessage(size int) []byte {
	var b bytes.Buffer
	b.WriteString("From: me@example.com\r\nTo: you@example.com\r\nSubject: big\r\n\r\n")
	line := strings.Repeat("QUJD", 19) + "\r\n"
	for b.Len() < size {
		b.WriteString(line)
	}
	return b.Bytes()
}

// TestSendRaw_SlowUploadOfLargeMessageDoesNotTimeOut pins that the SMTP I/O
// timeout is a stall timeout: a large message whose upload takes several
// times smtpIOTimeout in total — but keeps making progress — must be
// delivered, not cut off (a 10 MB attachment on a weak uplink easily exceeds
// 60 s). A connection that stops consuming mid-DATA must still fail fast.
func TestSendRaw_SlowUploadOfLargeMessageDoesNotTimeOut(t *testing.T) {
	origDial, origIO, origBuf, origChunk := smtpDialTimeout, smtpIOTimeout, smtpWriteBuffer, smtpDataChunk
	smtpDialTimeout = 2 * time.Second
	smtpIOTimeout = 1 * time.Second
	smtpWriteBuffer = 16 * 1024
	smtpDataChunk = 8 * 1024
	t.Cleanup(func() {
		smtpDialTimeout, smtpIOTimeout, smtpWriteBuffer, smtpDataChunk = origDial, origIO, origBuf, origChunk
	})

	t.Run("slow but progressing upload is delivered", func(t *testing.T) {
		// The throttle plus the tiny loopback buffers yield ~120 KB/s, so
		// 400 KB takes ~3 s in total (3× the 1 s timeout) while no single
		// chunk write blocks anywhere near 1 s.
		host, port, got := startSlowSMTP(t, 8*1024, 20*time.Millisecond, 0)
		msg := bigMessage(400 * 1024)
		start := time.Now()
		err := SendRaw(Config{Host: host, Port: port, User: "me@example.com", Password: "pw", From: "me@example.com"},
			[]string{"you@example.com"}, msg)
		if err != nil {
			t.Fatalf("slow upload failed after %v: %v", time.Since(start), err)
		}
		if elapsed := time.Since(start); elapsed < smtpIOTimeout {
			t.Fatalf("upload took %v — the throttle did not exceed smtpIOTimeout, test proves nothing", elapsed)
		}
		select {
		case data := <-got:
			if !bytes.Equal(data, msg) {
				t.Errorf("delivered %d bytes, want %d identical bytes", len(data), len(msg))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("server never received the full message")
		}
	})

	t.Run("upload that stalls mid-DATA fails fast", func(t *testing.T) {
		host, port, _ := startSlowSMTP(t, 8*1024, 0, 128*1024)
		start := time.Now()
		err := SendRaw(Config{Host: host, Port: port, User: "me@example.com", Password: "pw", From: "me@example.com"},
			[]string{"you@example.com"}, bigMessage(600*1024))
		if err == nil {
			t.Fatal("expected a timeout error when the server stops reading mid-DATA")
		}
		// One stalled chunk write (1 s) plus slack; without closing the raw
		// conn, tls close_notify added another 5 s here.
		if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
			t.Fatalf("stalled upload hung for %v, want ~smtpIOTimeout", elapsed)
		}
	})
}

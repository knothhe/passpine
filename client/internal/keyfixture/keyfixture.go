// Package keyfixture generates throwaway key files for tests. Nothing here is
// ever read from or written to a real key store.
package keyfixture

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type File struct {
	Name string // file name with a conventional extension
	Data []byte
	Role string
}

// PKCS12 returns the outer structure of a password-protected bundle around
// random data, including every byte value.
func PKCS12(t testing.TB) []byte {
	t.Helper()
	payload := make([]byte, 2048)
	must(t, second(rand.Read(payload)))
	for i := range 256 {
		payload[i] = byte(i)
	}
	inner, err := asn1.Marshal(struct {
		Type asn1.ObjectIdentifier
		Data []byte
	}{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}, payload})
	must(t, err)
	out, err := asn1.Marshal(struct {
		Version int
		Safe    asn1.RawValue
	}{3, asn1.RawValue{FullBytes: inner}})
	must(t, err)
	return out
}

// Files covers every kind of content a key entry has to preserve.
func Files(t testing.TB) []File {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	encode := func(data []byte) []byte { return []byte(base64.StdEncoding.EncodeToString(data)) }
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	must(t, err)
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	pkix8, err := x509.MarshalPKIXPublicKey(public)
	must(t, err)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fixture"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<32, 0)}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &ec.PublicKey, ec)
	must(t, err)
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	block, err := ssh.MarshalPrivateKey(private, "fixture")
	must(t, err)
	locked, err := ssh.MarshalPrivateKeyWithPassphrase(private, "fixture", []byte("fixture-passphrase"))
	must(t, err)
	sshPublic, err := ssh.NewPublicKey(public)
	must(t, err)
	return []File{
		{"update.key", encode(private.Seed()), "private"},
		{"update.pub", append(encode(public), '\n'), "public"},
		{"server.pem", privatePEM, "private"},
		{"server-crlf.pem", bytes.ReplaceAll(privatePEM, []byte("\n"), []byte("\r\n")), "private"},
		{"server-no-newline.pem", bytes.TrimSuffix(privatePEM, []byte("\n")), "private"},
		{"server.pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pkix8}), "public"},
		{"site.crt", certificatePEM, "certificate"},
		{"site-full.pem", append(append([]byte{}, certificatePEM...), privatePEM...), "bundle"},
		{"id_ed25519", pem.EncodeToMemory(block), "private"},
		{"id_ed25519_locked", pem.EncodeToMemory(locked), "private"},
		{"id_ed25519.pub", ssh.MarshalAuthorizedKey(sshPublic), "public"},
		{"signing.p12", PKCS12(t), "bundle"},
		{"signing.pfx", append(PKCS12(t), "\r\n"...), "other"},
		{"private.der", pkcs8, "private"},
		{"site.cer", certificate, "certificate"},
	}
}

func second[T any](_ T, err error) error { return err }

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

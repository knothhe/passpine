package vault

import (
	"bytes"
	"crypto/dsa"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/ProtonMail/go-crypto/openpgp"
	"golang.org/x/crypto/ssh"
)

// MaxKeyFileSize bounds imported key files. It stays well below the entry
// limit so that a binary entry still fits in an encrypted recovery record.
const MaxKeyFileSize = 4 << 20

// MaxEntrySize is the largest content an entry can hold.
const MaxEntrySize = maxPlaintextSize

type KeyRole string

const (
	KeyPrivate     KeyRole = "private"
	KeyPublic      KeyRole = "public"
	KeyCertificate KeyRole = "certificate"
	KeyBundle      KeyRole = "bundle" // certificates together with a private key
	KeyOther       KeyRole = "other"  // recognized container or unknown binary data
)

type KeyProtection string

const (
	KeyProtectionUnknown KeyProtection = ""
	KeyEncrypted         KeyProtection = "encrypted"
	KeyUnprotected       KeyProtection = "none"
)

// KeyInfo describes an entry whose whole content is a key or certificate file.
// It never contains key material.
type KeyInfo struct {
	Role        KeyRole       `json:"role"`
	Format      string        `json:"format,omitempty"`
	Algorithm   string        `json:"algorithm,omitempty"`
	Protection  KeyProtection `json:"protection,omitempty"`
	Fingerprint string        `json:"fingerprint,omitempty"`
	SHA256      string        `json:"sha256"`
	Size        int           `json:"size"`
	Text        bool          `json:"text"`
}

// Secret reports whether the content must stay hidden until requested. Data
// that could not be identified is treated as secret.
func (k KeyInfo) Secret() bool { return k.Role != KeyPublic && k.Role != KeyCertificate }

// IsText reports whether content survives text editors, JSON and clipboards.
func IsText(raw string) bool { return utf8.ValidString(raw) && !strings.Contains(raw, "\x00") }

var keyExtensions = map[string]bool{
	".pem": true, ".key": true, ".p12": true, ".pfx": true, ".p8": true, ".pk8": true, ".der": true,
	".ppk": true, ".crt": true, ".cer": true, ".pub": true, ".jks": true, ".keystore": true,
}

func hasKeyExtension(name string) bool { return keyExtensions[strings.ToLower(path.Ext(name))] }

// KeyNameHints reports the entries that look like key files by name alone. It
// is a hint for locked listings; ClassifyKey decides from the content.
func KeyNameHints(paths []string) map[string]bool {
	present := make(map[string]bool, len(paths))
	for _, name := range paths {
		present[name] = true
	}
	hints := map[string]bool{}
	for _, name := range paths {
		base := strings.ToLower(path.Base(name))
		switch base {
		case "id_rsa", "id_dsa", "id_ecdsa", "id_ecdsa_sk", "id_ed25519", "id_ed25519_sk":
			hints[name] = true
			continue
		}
		if !hasKeyExtension(name) {
			continue
		}
		if path.Ext(base) != ".pub" {
			hints[name] = true
			continue
		}
		// .pub is also a public top-level domain, so a lone "example.pub" may
		// be a login. A matching private entry or a site folder settles it.
		if private := RelatedKey(name, func(name string) bool { return present[name] }); private != "" {
			hints[name], hints[private] = true, true
		} else if strings.Contains(path.Dir(name), ".") && path.Dir(name) != "." {
			hints[name] = true
		}
	}
	return hints
}

// RelatedKey finds the other half of a key pair by its conventional name: X or
// X.key next to X.pub, or X.key next to X.key.pub.
func RelatedKey(name string, exists func(string) bool) string {
	extension := path.Ext(name)
	stem := strings.TrimSuffix(name, extension)
	candidates := []string{name + ".pub"}
	if strings.EqualFold(extension, ".pub") {
		candidates = []string{stem, stem + ".key", stem + ".pem", stem + ".p8", stem + ".pk8", stem + ".ppk", stem + ".der"}
	} else if hasKeyExtension(name) {
		candidates = append(candidates, stem+".pub")
	}
	for _, candidate := range candidates {
		if exists(candidate) {
			return candidate
		}
	}
	return ""
}

// ClassifyKey identifies content that is a key file rather than a login. The
// first line of a login is its password, so only content that starts as a known
// key format qualifies. A bare Base64 or hex value is indistinguishable from a
// generated password and counts as a key only under a key file name.
func ClassifyKey(name, raw string) *KeyInfo {
	info := classifyKey(name, raw)
	if info == nil {
		return nil
	}
	digest := sha256.Sum256([]byte(raw))
	info.SHA256, info.Size, info.Text = hex.EncodeToString(digest[:]), len(raw), IsText(raw)
	return info
}

func classifyKey(name, raw string) *KeyInfo {
	if raw == "" {
		return nil
	}
	if !IsText(raw) {
		return classifyBinary(name, []byte(raw))
	}
	text := strings.TrimLeft(strings.TrimPrefix(raw, "\ufeff"), " \t\r\n")
	first, rest, _ := strings.Cut(text, "\n")
	first = strings.TrimSpace(first)
	switch {
	case strings.HasPrefix(first, "-----BEGIN "):
		return classifyPEM([]byte(text))
	case (first == "Bag Attributes" || first == "Certificate:" || strings.HasPrefix(first, "subject=")) && strings.Contains(rest, "-----BEGIN "):
		return classifyPEM([]byte(text))
	case strings.HasPrefix(first, "---- BEGIN SSH2 "):
		return &KeyInfo{Role: KeyPublic, Format: "SSH2"}
	case strings.HasPrefix(first, "PuTTY-User-Key-File-"):
		return classifyPuTTY(first, rest)
	case strings.HasPrefix(first, "untrusted comment:"):
		return classifyMinisign(rest)
	case strings.HasPrefix(first, "AGE-SECRET-KEY-"):
		return &KeyInfo{Role: KeyPrivate, Format: "age", Protection: KeyUnprotected}
	case strings.HasPrefix(first, "# created: ") && strings.Contains(rest, "\nAGE-SECRET-KEY-"):
		return &KeyInfo{Role: KeyPrivate, Format: "age", Protection: KeyUnprotected}
	case strings.HasPrefix(first, "ssh-") || strings.HasPrefix(first, "ecdsa-sha2-") || strings.HasPrefix(first, "sk-"):
		if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(first)); err == nil {
			info := &KeyInfo{Role: KeyPublic, Format: "OpenSSH"}
			describeSSH(info, key)
			return info
		}
	}
	if hasKeyExtension(name) {
		return classifyEncoded(name, strings.TrimSpace(text))
	}
	return nil
}

// Lengths of raw public, private and combined keys on common curves.
var rawKeyLengths = map[int]bool{32: true, 33: true, 48: true, 49: true, 57: true, 64: true, 65: true, 96: true, 97: true}

func classifyEncoded(name, value string) *KeyInfo {
	// Base64 may be wrapped, but every line has to be part of the value.
	compact := strings.NewReplacer("\r", "", "\n", "").Replace(value)
	if len(compact) < 40 {
		return nil
	}
	info := &KeyInfo{Role: KeyPrivate, Protection: KeyUnprotected}
	if strings.EqualFold(path.Ext(name), ".pub") {
		info.Role, info.Protection = KeyPublic, KeyProtectionUnknown
	}
	if data, err := hex.DecodeString(compact); err == nil {
		wipe(data)
		if !rawKeyLengths[len(data)] {
			return nil
		}
		info.Format = "Hex"
		return info
	}
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(compact, "="))
	if err != nil {
		return nil
	}
	defer wipe(data)
	if inner, ok := strings.CutPrefix(string(data), "untrusted comment:"); ok {
		_, rest, _ := strings.Cut(inner, "\n")
		return classifyMinisign(rest)
	}
	if der := classifyDER(data); der != nil {
		der.Format = "Base64 " + der.Format
		return der
	}
	if !rawKeyLengths[len(data)] {
		return nil
	}
	info.Format = "Base64"
	return info
}

func classifyPEM(data []byte) *KeyInfo {
	info := &KeyInfo{Role: KeyOther, Format: "PEM"}
	if bytes.Contains(data, []byte("-----BEGIN PGP ")) {
		info.Format = "OpenPGP"
		private := bytes.Contains(data, []byte("-----BEGIN PGP PRIVATE KEY BLOCK"))
		if private {
			info.Role = KeyPrivate
		} else if bytes.Contains(data, []byte("-----BEGIN PGP PUBLIC KEY BLOCK")) {
			info.Role = KeyPublic
		}
		if keys, err := parseKeys(data); err == nil {
			describeOpenPGP(info, keys)
		}
		return info
	}
	private, certificate, public := false, false, false
	// Decide the role from every header, including blocks that do not decode:
	// a damaged private key must still be treated as one.
	for _, line := range bytes.Split(data, []byte("\n")) {
		label, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("-----BEGIN "))
		if !ok {
			continue
		}
		switch {
		case bytes.Contains(label, []byte("PRIVATE")):
			private = true
		case bytes.Contains(label, []byte("CERTIFICATE")) || bytes.HasPrefix(label, []byte("PKCS7")):
			certificate = true
		case bytes.Contains(label, []byte("PUBLIC")):
			public = true
		}
	}
	switch {
	case private && certificate:
		info.Role = KeyBundle
	case private:
		info.Role = KeyPrivate
	case certificate:
		info.Role = KeyCertificate
	case public:
		info.Role = KeyPublic
	}
	for rest := data; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		describePEMBlock(info, block)
		wipe(block.Bytes)
	}
	return info
}

func describePEMBlock(info *KeyInfo, block *pem.Block) {
	if strings.Contains(block.Type, "PRIVATE") {
		algorithm, protection := info.Algorithm, KeyProtectionUnknown
		switch {
		case block.Type == "OPENSSH PRIVATE KEY":
			info.Format = "OpenSSH"
			described := KeyInfo{}
			protection = describeOpenSSH(&described, block.Bytes)
			algorithm, info.Fingerprint = described.Algorithm, described.Fingerprint
		case block.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED"):
			protection = KeyEncrypted
			if name, ok := strings.CutSuffix(block.Type, " PRIVATE KEY"); ok && name != "ENCRYPTED" {
				algorithm = name
			}
		default:
			if der := classifyDER(block.Bytes); der != nil && der.Role == KeyPrivate {
				algorithm = der.Algorithm
			}
			protection = KeyUnprotected
		}
		info.Algorithm = algorithm
		// One unprotected key makes the whole file unprotected.
		if info.Protection != KeyUnprotected {
			info.Protection = protection
		}
		return
	}
	if info.Algorithm == "" && !info.Secret() {
		if der := classifyDER(block.Bytes); der != nil {
			info.Algorithm = der.Algorithm
		}
	}
}

// describeOpenSSH reads only the unencrypted header, which names the cipher and
// carries the public key.
func describeOpenSSH(info *KeyInfo, data []byte) KeyProtection {
	data, ok := bytes.CutPrefix(data, []byte("openssh-key-v1\x00"))
	if !ok {
		return KeyProtectionUnknown
	}
	var header struct {
		Cipher, KDF, Options string
		Count                uint32
		Public               []byte
		Rest                 []byte `ssh:"rest"`
	}
	if ssh.Unmarshal(data, &header) != nil {
		return KeyProtectionUnknown
	}
	if key, err := ssh.ParsePublicKey(header.Public); err == nil {
		describeSSH(info, key)
	}
	if header.Cipher == "none" {
		return KeyUnprotected
	}
	return KeyEncrypted
}

func describeSSH(info *KeyInfo, key ssh.PublicKey) {
	info.Fingerprint, info.Algorithm = ssh.FingerprintSHA256(key), key.Type()
	if certificate, ok := key.(*ssh.Certificate); ok {
		info.Role, key = KeyCertificate, certificate.Key
	}
	if public, ok := key.(ssh.CryptoPublicKey); ok {
		if name := algorithmName(public.CryptoPublicKey()); name != "" {
			info.Algorithm = name
		}
	}
	if strings.HasPrefix(key.Type(), "sk-") {
		info.Algorithm = strings.TrimSpace(info.Algorithm + " (FIDO)")
	}
}

func classifyPuTTY(first, rest string) *KeyInfo {
	info := &KeyInfo{Role: KeyPrivate, Format: "PuTTY"}
	if _, algorithm, ok := strings.Cut(first, ":"); ok {
		info.Algorithm = strings.TrimSpace(algorithm)
	}
	for _, line := range strings.Split(rest, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "Encryption:"); ok {
			info.Protection = KeyEncrypted
			if strings.TrimSpace(value) == "none" {
				info.Protection = KeyUnprotected
			}
			break
		}
	}
	return info
}

// classifyMinisign covers minisign and signify files, whose lengths identify
// their kind.
func classifyMinisign(rest string) *KeyInfo {
	info := &KeyInfo{Role: KeyOther, Format: "minisign"}
	line, _, _ := strings.Cut(rest, "\n")
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
	if err != nil {
		return info
	}
	defer wipe(data)
	switch len(data) {
	case 42:
		info.Role, info.Algorithm = KeyPublic, "Ed25519"
	case 158:
		info.Role, info.Algorithm, info.Protection = KeyPrivate, "Ed25519", KeyEncrypted
		if data[2] == 0 && data[3] == 0 {
			info.Protection = KeyUnprotected
		}
	case 104:
		info.Role, info.Format, info.Algorithm, info.Protection = KeyPrivate, "signify", "Ed25519", KeyEncrypted
		if binary.BigEndian.Uint32(data[4:8]) == 0 {
			info.Protection = KeyUnprotected
		}
	}
	return info
}

func classifyBinary(name string, data []byte) *KeyInfo {
	if info := classifyDER(data); info != nil {
		return info
	}
	if bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfe, 0xed}) || bytes.HasPrefix(data, []byte{0xce, 0xce, 0xce, 0xce}) {
		return &KeyInfo{Role: KeyBundle, Format: "Java KeyStore"}
	}
	// Some tools write PKCS#12 with indefinite BER lengths.
	if bytes.HasPrefix(data, []byte{0x30, 0x80, 0x02, 0x01, 0x03}) {
		return &KeyInfo{Role: KeyBundle, Format: "PKCS#12"}
	}
	if data[0]&0x80 != 0 {
		if keys, err := openpgp.ReadKeyRing(bytes.NewReader(data)); err == nil && len(keys) != 0 {
			info := &KeyInfo{Role: KeyPublic, Format: "OpenPGP"}
			describeOpenPGP(info, keys)
			return info
		}
	}
	// Text in a legacy encoding is still a login; NUL bytes are never text.
	if hasKeyExtension(name) || bytes.IndexByte(data, 0) >= 0 {
		return &KeyInfo{Role: KeyOther}
	}
	return nil
}

func classifyDER(data []byte) *KeyInfo {
	var sequence asn1.RawValue
	rest, err := asn1.Unmarshal(data, &sequence)
	if err != nil || len(rest) != 0 || sequence.Tag != asn1.TagSequence || !sequence.IsCompound || len(sequence.Bytes) == 0 {
		return nil
	}
	info := &KeyInfo{Role: KeyOther, Format: "DER"}
	private := func(key any) *KeyInfo {
		info.Role, info.Protection, info.Algorithm = KeyPrivate, KeyUnprotected, algorithmName(key)
		return info
	}
	if key, err := x509.ParsePKCS8PrivateKey(data); err == nil {
		return private(key)
	}
	if key, err := x509.ParsePKCS1PrivateKey(data); err == nil {
		return private(key)
	}
	if key, err := x509.ParseECPrivateKey(data); err == nil {
		return private(key)
	}
	if certificate, err := x509.ParseCertificate(data); err == nil {
		info.Role, info.Algorithm = KeyCertificate, algorithmName(certificate.PublicKey)
		return info
	}
	if key, err := x509.ParsePKIXPublicKey(data); err == nil {
		info.Role, info.Algorithm = KeyPublic, algorithmName(key)
		return info
	}
	if key, err := x509.ParsePKCS1PublicKey(data); err == nil {
		info.Role, info.Algorithm = KeyPublic, algorithmName(key)
		return info
	}
	var first, second asn1.RawValue
	if rest, err = asn1.Unmarshal(sequence.Bytes, &first); err != nil {
		return nil
	}
	if _, err = asn1.Unmarshal(rest, &second); err != nil {
		return info
	}
	switch {
	case first.Tag == asn1.TagInteger && bytes.Equal(first.Bytes, []byte{3}) && second.Tag == asn1.TagSequence:
		// The password also protects the listing, so it cannot be inspected.
		info.Role, info.Format = KeyBundle, "PKCS#12"
	case first.Tag == asn1.TagInteger && bytes.Equal(first.Bytes, []byte{0}) && second.Tag == asn1.TagSequence:
		// PKCS#8 with an algorithm the standard library does not know.
		info.Role, info.Protection = KeyPrivate, KeyUnprotected
	case first.Tag == asn1.TagSequence && second.Tag == asn1.TagOctetString:
		// EncryptedPrivateKeyInfo: algorithm followed by encrypted data.
		info.Role, info.Protection = KeyPrivate, KeyEncrypted
	}
	return info
}

func algorithmName(key any) string {
	switch key := key.(type) {
	case *rsa.PrivateKey:
		return algorithmName(&key.PublicKey)
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", key.N.BitLen())
	case *ecdsa.PrivateKey:
		return algorithmName(&key.PublicKey)
	case *ecdsa.PublicKey:
		return "ECDSA " + key.Curve.Params().Name
	case ed25519.PrivateKey, ed25519.PublicKey:
		return "Ed25519"
	case *dsa.PublicKey:
		return "DSA"
	}
	return ""
}

func describeOpenPGP(info *KeyInfo, keys openpgp.EntityList) {
	info.Fingerprint = fingerprint(keys[0])
	for _, key := range keys {
		if !hasSecret(key) {
			continue
		}
		info.Role = KeyPrivate
		if info.Protection == KeyProtectionUnknown {
			info.Protection = KeyEncrypted
		}
		if key.PrivateKey != nil && !key.PrivateKey.Dummy() && !key.PrivateKey.Encrypted {
			info.Protection = KeyUnprotected
		}
		for _, subkey := range key.Subkeys {
			if subkey.PrivateKey != nil && !subkey.PrivateKey.Dummy() && !subkey.PrivateKey.Encrypted {
				info.Protection = KeyUnprotected
			}
		}
	}
}

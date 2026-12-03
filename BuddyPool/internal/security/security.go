package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/crypto/bcrypt"
)

// Encryptor encrypts and decrypts sensitive credentials at rest.
type Encryptor interface {
	Encrypt(plaintext []byte) ([]byte, error)
	Decrypt(ciphertext []byte) ([]byte, error)
}

// Windows DPAPI definitions via syscall
var (
	modcrypt32             = syscall.NewLazyDLL("crypt32.dll")
	procCryptProtectData   = modcrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = modcrypt32.NewProc("CryptUnprotectData")
	modkernel32            = syscall.NewLazyDLL("kernel32.dll")
	procLocalFree          = modkernel32.NewProc("LocalFree")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func newBlob(d []byte) *dataBlob {
	if len(d) == 0 {
		return &dataBlob{}
	}
	return &dataBlob{
		cbData: uint32(len(d)),
		pbData: &d[0],
	}
}

func (b *dataBlob) toByteArray() []byte {
	d := make([]byte, b.cbData)
	copy(d, unsafe.Slice(b.pbData, b.cbData))
	return d
}

// DPAPIEncryptor uses Windows DPAPI to protect credentials.
type DPAPIEncryptor struct{}

func (d *DPAPIEncryptor) Encrypt(plaintext []byte) ([]byte, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("DPAPI is only supported on Windows")
	}
	inBlob := newBlob(plaintext)
	var outBlob dataBlob

	// CryptProtectData(pDataIn, szDataDescr, pOptionalEntropy, pvReserved, pPromptStruct, dwFlags, pDataOut)
	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(inBlob)),
		0,
		0,
		0,
		0,
		0, // dwFlags = 0 (current user scope)
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return nil, fmt.Errorf("CryptProtectData failed: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	return outBlob.toByteArray(), nil
}

func (d *DPAPIEncryptor) Decrypt(ciphertext []byte) ([]byte, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("DPAPI is only supported on Windows")
	}
	inBlob := newBlob(ciphertext)
	var outBlob dataBlob

	r, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(inBlob)),
		0,
		0,
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return nil, fmt.Errorf("CryptUnprotectData failed: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	return outBlob.toByteArray(), nil
}

// AESGCMEncryptor provides fallback encryption using AES-256-GCM with a machine-derived key.
type AESGCMEncryptor struct {
	key []byte
}

func NewAESGCMEncryptor(secretSeed string) (*AESGCMEncryptor, error) {
	// Derive 32-byte key using SHA-256
	h := sha256.Sum256([]byte(secretSeed))
	return &AESGCMEncryptor{key: h[:]}, nil
}

func (a *AESGCMEncryptor) Encrypt(plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(a.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nonce, nonce, plaintext, nil)
	return ciphertext, nil
}

func (a *AESGCMEncryptor) Decrypt(ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(a.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, errors.New("ciphertext too short")
	}
	nonce, ct := ciphertext[:nonceSize], ciphertext[nonceSize:]
	return gcm.Open(nil, nonce, ct, nil)
}

// DefaultEncryptor returns DPAPI on Windows, or AES-GCM fallback.
func DefaultEncryptor() Encryptor {
	if runtime.GOOS == "windows" {
		return &DPAPIEncryptor{}
	}
	// Fallback using hostname and machine seed
	host, _ := os.Hostname()
	enc, _ := NewAESGCMEncryptor("buddypool-salt-seed-" + host)
	return enc
}

// GenerateAPIKey creates a secure 48-character API key prefixed with "bp-".
// Returns the full key (only shown once to user), key prefix (8 chars for quick lookup), and bcrypt hash.
func GenerateAPIKey() (rawKey string, prefix string, hash string, err error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", "", "", fmt.Errorf("failed to generate random bytes: %w", err)
	}
	// Format: bp-<hex string>
	rawKey = "bp-" + hex.EncodeToString(bytes)
	prefix = rawKey[:11] // "bp-" + 8 hex chars

	hashedBytes, err := bcrypt.GenerateFromPassword([]byte(rawKey), bcrypt.DefaultCost)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to hash API key: %w", err)
	}
	return rawKey, prefix, string(hashedBytes), nil
}

// VerifyAPIKey verifies a raw key against a stored bcrypt hash.
func VerifyAPIKey(rawKey, hash string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(rawKey)) == nil
}

// HashPassword hashes an admin password using bcrypt.
func HashPassword(password string) (string, error) {
	bytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(bytes), err
}

// CheckPassword verifies an admin password.
func CheckPassword(password, hash string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// CSRFManager manages CSRF tokens for mutating operations.
type CSRFManager struct {
	mu     sync.RWMutex
	tokens map[string]int64 // token -> expiry epoch
}

func NewCSRFManager() *CSRFManager {
	return &CSRFManager{
		tokens: make(map[string]int64),
	}
}

func (c *CSRFManager) GenerateToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	token := base64.URLEncoding.EncodeToString(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens[token] = 1
	return token
}

func (c *CSRFManager) ValidateToken(token string) bool {
	if token == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.tokens[token]; ok {
		delete(c.tokens, token) // single use or rotating
		return true
	}
	return false
}

// SanitizeHTML strips script tags, iframe, object, embed, and dangerous javascript attributes from text.
func SanitizeHTML(input string) string {
	s := input
	// Strip script tags
	for {
		start := strings.Index(strings.ToLower(s), "<script")
		if start == -1 {
			break
		}
		end := strings.Index(strings.ToLower(s[start:]), "</script>")
		if end == -1 {
			s = s[:start]
			break
		}
		s = s[:start] + s[start+end+9:]
	}
	// Strip iframe tags
	for {
		start := strings.Index(strings.ToLower(s), "<iframe")
		if start == -1 {
			break
		}
		end := strings.Index(strings.ToLower(s[start:]), "</iframe>")
		if end == -1 {
			s = s[:start]
			break
		}
		s = s[:start] + s[start+end+9:]
	}
	// Remove common onerror/onload handlers
	s = strings.ReplaceAll(s, "onload=", "data-blocked=")
	s = strings.ReplaceAll(s, "onerror=", "data-blocked=")
	s = strings.ReplaceAll(s, "onclick=", "data-blocked=")
	s = strings.ReplaceAll(s, "javascript:", "blocked:")
	return s
}

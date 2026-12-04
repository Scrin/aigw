package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// TokenPrefix starts every token aigw generates, so secret scanners and people can recognise one.
const TokenPrefix = "aigw_"

// NewToken returns a new random token with 256 bits of entropy and its config hash.
func NewToken() (token, hash string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("reading random bytes: %w", err)
	}
	token = TokenPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	return token, HashToken(token), nil
}

// HashToken returns a token's config hash, sha256:<hex>.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseTokenHash reads a config hash, sha256:<hex>.
func ParseTokenHash(s string) ([32]byte, error) {
	var sum [32]byte
	hexPart, ok := strings.CutPrefix(s, "sha256:")
	if !ok {
		return sum, errors.New(`a token hash starts with "sha256:"`)
	}
	b, err := hex.DecodeString(hexPart)
	if err != nil || len(b) != len(sum) {
		return sum, errors.New("a token hash is sha256: and 64 hex digits")
	}
	copy(sum[:], b)
	return sum, nil
}

// Hash is a parsed argon2id hash in the PHC string format.
type Hash struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

// The argon2id parameters `aigw hash` uses: one of the configurations OWASP's password storage cheat sheet recommends
// (19 MiB of memory, two passes, one thread). They're stored in each hash, so they can be raised later.
const (
	hashMemory  = 19 * 1024
	hashTime    = 2
	hashThreads = 1
	saltLen     = 16
	keyLen      = 32
)

// HashPassword hashes a password with argon2id and returns the PHC string the config takes.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("reading random bytes: %w", err)
	}
	h := &Hash{memory: hashMemory, time: hashTime, threads: hashThreads, salt: salt}
	h.key = argon2.IDKey([]byte(password), salt, h.time, h.memory, h.threads, keyLen)
	return h.String(), nil
}

// String writes the hash in the PHC string format.
func (h *Hash) String() string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, h.memory, h.time, h.threads,
		base64.RawStdEncoding.EncodeToString(h.salt), base64.RawStdEncoding.EncodeToString(h.key))
}

// ParseHash reads an argon2id hash in the PHC string format.
func ParseHash(s string) (*Hash, error) {
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return nil, errors.New("not an argon2id hash ($argon2id$v=19$m=…,t=…,p=…$salt$hash)")
	}
	if parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return nil, fmt.Errorf("argon2 version %q isn't v=%d", parts[2], argon2.Version)
	}
	h := &Hash{}
	for kv := range strings.SplitSeq(parts[3], ",") {
		k, v, _ := strings.Cut(kv, "=")
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("argon2id parameter %q isn't a number", kv)
		}
		switch k {
		case "m":
			h.memory = uint32(n)
		case "t":
			h.time = uint32(n)
		case "p":
			if n > 255 {
				return nil, errors.New("argon2id parallelism is at most 255")
			}
			h.threads = uint8(n)
		default:
			return nil, fmt.Errorf("unknown argon2id parameter %q", k)
		}
	}
	if h.memory == 0 || h.time == 0 || h.threads == 0 {
		return nil, errors.New("argon2id needs m, t and p, each more than 0")
	}
	var err error
	if h.salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(h.salt) == 0 {
		return nil, errors.New("the argon2id salt isn't base64")
	}
	if h.key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil || len(h.key) == 0 || len(h.key) > 1024 {
		return nil, errors.New("the argon2id hash isn't base64")
	}
	return h, nil
}

// Verify reports whether password matches, comparing in constant time.
func (h *Hash) Verify(password string) bool {
	key := argon2.IDKey([]byte(password), h.salt, h.time, h.memory, h.threads, uint32(len(h.key))) //nolint:gosec // at most 1024, checked when parsed
	return constantEqual(key, h.key)
}

// dummy returns a hash of the same cost with a random key, to check unknown users against.
func (h *Hash) dummy() *Hash {
	salt := make([]byte, len(h.salt))
	key := make([]byte, len(h.key))
	_, _ = rand.Read(salt)
	_, _ = rand.Read(key)
	return &Hash{memory: h.memory, time: h.time, threads: h.threads, salt: salt, key: key}
}

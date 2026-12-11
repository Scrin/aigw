package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// The config's validation and auth read credential hashes with these parsers, and nothing else does: a hash the
// config takes, or a client made in the web UI, is always one auth can check. Two checks that disagree would let a
// hash in that auth then refuses at runtime.

// maxHashKey bounds an argon2id hash's key, whose length auth derives on every check: `aigw hash` writes 32 bytes, so
// 1 KiB leaves room for any real hash and keeps a hostile one from making each check expensive.
const maxHashKey = 1024

// PasswordHash is an argon2id hash in the PHC string format, as `aigw hash` writes it, read into its parts.
type PasswordHash struct {
	Memory, Time uint32
	Threads      uint8
	Salt, Key    []byte
}

// ParsePasswordHash reads an argon2id hash in the PHC string format: $argon2id$v=19$m=…,t=…,p=…$salt$hash.
func ParsePasswordHash(s string) (PasswordHash, error) {
	var h PasswordHash
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return h, errors.New("isn't an argon2id hash ($argon2id$v=19$m=…,t=…,p=…$salt$hash)")
	}
	if parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return h, fmt.Errorf("argon2 version %q isn't v=%d", parts[2], argon2.Version)
	}
	seen := map[string]bool{}
	for kv := range strings.SplitSeq(parts[3], ",") {
		k, v, _ := strings.Cut(kv, "=")
		if seen[k] {
			return h, fmt.Errorf("argon2id parameter %q is given twice", k)
		}
		seen[k] = true
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return h, fmt.Errorf("argon2id parameter %q isn't a number", kv)
		}
		switch k {
		case "m":
			h.Memory = uint32(n)
		case "t":
			h.Time = uint32(n)
		case "p":
			if n > 255 {
				return h, errors.New("argon2id parallelism is at most 255")
			}
			h.Threads = uint8(n)
		default:
			return h, fmt.Errorf("unknown argon2id parameter %q", k)
		}
	}
	if h.Memory == 0 || h.Time == 0 || h.Threads == 0 {
		return h, errors.New("argon2id needs m, t and p, each more than 0")
	}
	var err error
	if h.Salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(h.Salt) == 0 {
		return h, errors.New("the argon2id salt isn't base64 (is part of it missing?)")
	}
	if h.Key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil || len(h.Key) == 0 || len(h.Key) > maxHashKey {
		return h, fmt.Errorf("the argon2id hash isn't base64 of at most %d bytes (is part of it missing?)", maxHashKey)
	}
	return h, nil
}

// ParseTokenHash reads a token's hash, sha256:<64 lowercase hex digits>, as `aigw token` writes it.
func ParseTokenHash(s string) ([32]byte, error) {
	var sum [32]byte
	if !tokenHashRE.MatchString(s) {
		return sum, errors.New("isn't sha256:<64 lowercase hex digits>")
	}
	if _, err := hex.Decode(sum[:], []byte(strings.TrimPrefix(s, "sha256:"))); err != nil {
		return sum, errors.New("isn't sha256:<64 lowercase hex digits>")
	}
	return sum, nil
}

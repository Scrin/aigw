// Package backend is aigw's side of every backend: the HTTP client with its credentials, TLS, timeouts, pool and
// extra headers, the discovery of its models, and the registry of what each backend serves.
package backend

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"

	"github.com/Scrin/aigw/internal/config"
)

// Secrets are a backend's secret values, read from files and environment variables at startup.
type Secrets struct {
	// Authorization is the Authorization header value aigw sends, or "" for a backend without credentials.
	Authorization string
	// Set are the fixed headers aigw adds to every request, by canonical name.
	Set map[string]string
}

// ResolveSecrets reads every backend's secrets, so a missing file or variable stops startup.
func ResolveSecrets(cfg *config.Config, env config.Env) (map[string]Secrets, error) {
	out := map[string]Secrets{}
	var errs []error
	for _, b := range cfg.Backends {
		s := Secrets{Set: map[string]string{}}
		if a := b.Auth; a != nil {
			switch {
			case a.Bearer != nil:
				tok, err := env.Secret(a.Bearer.TokenFile, a.Bearer.TokenEnv)
				if err != nil {
					errs = append(errs, fmt.Errorf("backends[%s].auth.bearer: %w", b.Name, err))
				}
				s.Authorization = "Bearer " + tok
			case a.Basic != nil:
				pw, err := env.Secret(a.Basic.PasswordFile, a.Basic.PasswordEnv)
				if err != nil {
					errs = append(errs, fmt.Errorf("backends[%s].auth.basic: %w", b.Name, err))
				}
				s.Authorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(a.Basic.Username+":"+pw))
			}
		}
		for name, ref := range b.Headers.Set {
			v, err := env.Secret(ref.ValueFile, ref.ValueEnv)
			if err != nil {
				errs = append(errs, fmt.Errorf("backends[%s].headers.set.%s: %w", b.Name, name, err))
			}
			s.Set[http.CanonicalHeaderKey(name)] = v
		}
		out[b.Name] = s
	}
	return out, errors.Join(errs...)
}

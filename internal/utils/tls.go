/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package utils

import (
	"crypto/tls"
	"fmt"
	"strings"
)

type TLSOptions struct {
	MinVersion       string
	CipherSuites     string
	CurvePreferences string
}

var tlsVersions = map[string]uint16{
	"VersionTLS12": tls.VersionTLS12,
	"VersionTLS13": tls.VersionTLS13,
}

var cipherSuites = func() map[string]uint16 {
	m := make(map[string]uint16)
	for _, cs := range tls.CipherSuites() {
		m[cs.Name] = cs.ID
	}
	return m
}()

var curveIDs = func() map[string]tls.CurveID {
	ids := []tls.CurveID{
		tls.CurveP256, tls.CurveP384, tls.CurveP521, tls.X25519,
		tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024,
	}
	m := make(map[string]tls.CurveID, len(ids))
	for _, id := range ids {
		m[id.String()] = id
	}
	return m
}()

// BuildTLSConfig parses TLSOptions into a *tls.Config.
// Empty option values leave the corresponding field unset (Go defaults apply).
func BuildTLSConfig(opts TLSOptions) (*tls.Config, error) {
	cfg := &tls.Config{}

	if opts.MinVersion != "" {
		v, ok := tlsVersions[opts.MinVersion]
		if !ok {
			return nil, fmt.Errorf("unsupported TLS version %q", opts.MinVersion)
		}
		cfg.MinVersion = v
	}

	if opts.CipherSuites != "" {
		names := strings.Split(opts.CipherSuites, ",")
		suites := make([]uint16, 0, len(names))
		for _, name := range names {
			name = strings.TrimSpace(name)
			id, ok := cipherSuites[name]
			if !ok {
				return nil, fmt.Errorf("unsupported cipher suite %q", name)
			}
			suites = append(suites, id)
		}
		if len(suites) == 0 {
			return nil, fmt.Errorf("no valid cipher suites specified")
		}
		cfg.CipherSuites = suites
	}

	if opts.CurvePreferences != "" {
		names := strings.Split(opts.CurvePreferences, ",")
		curves := make([]tls.CurveID, 0, len(names))
		for _, name := range names {
			name = strings.TrimSpace(name)
			id, ok := curveIDs[name]
			if !ok {
				return nil, fmt.Errorf("unsupported curve %q", name)
			}
			curves = append(curves, id)
		}
		if len(curves) == 0 {
			return nil, fmt.Errorf("no valid curves specified")
		}
		cfg.CurvePreferences = curves
	}

	return cfg, nil
}

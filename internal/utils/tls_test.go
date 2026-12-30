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
	"testing"
)

func TestBuildTLSConfig(t *testing.T) {
	tests := []struct {
		name    string
		opts    TLSOptions
		wantErr bool
		check   func(t *testing.T, cfg *tls.Config)
	}{
		{
			name: "empty options returns Go defaults",
			opts: TLSOptions{},
			check: func(t *testing.T, cfg *tls.Config) {
				if cfg.MinVersion != 0 {
					t.Errorf("expected MinVersion 0, got %d", cfg.MinVersion)
				}
				if cfg.CipherSuites != nil {
					t.Errorf("expected nil CipherSuites, got %v", cfg.CipherSuites)
				}
				if cfg.CurvePreferences != nil {
					t.Errorf("expected nil CurvePreferences, got %v", cfg.CurvePreferences)
				}
			},
		},
		{
			name: "valid VersionTLS12",
			opts: TLSOptions{MinVersion: "VersionTLS12"},
			check: func(t *testing.T, cfg *tls.Config) {
				if cfg.MinVersion != tls.VersionTLS12 {
					t.Errorf("expected VersionTLS12 (%d), got %d", tls.VersionTLS12, cfg.MinVersion)
				}
			},
		},
		{
			name: "valid VersionTLS13",
			opts: TLSOptions{MinVersion: "VersionTLS13"},
			check: func(t *testing.T, cfg *tls.Config) {
				if cfg.MinVersion != tls.VersionTLS13 {
					t.Errorf("expected VersionTLS13 (%d), got %d", tls.VersionTLS13, cfg.MinVersion)
				}
			},
		},
		{
			name:    "invalid TLS version",
			opts:    TLSOptions{MinVersion: "VersionTLS11"},
			wantErr: true,
		},
		{
			name: "single cipher suite",
			opts: TLSOptions{CipherSuites: "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"},
			check: func(t *testing.T, cfg *tls.Config) {
				if len(cfg.CipherSuites) != 1 {
					t.Fatalf("expected 1 cipher suite, got %d", len(cfg.CipherSuites))
				}
				if cfg.CipherSuites[0] != tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 {
					t.Errorf("unexpected cipher suite ID: %d", cfg.CipherSuites[0])
				}
			},
		},
		{
			name: "multiple cipher suites with whitespace",
			opts: TLSOptions{CipherSuites: "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384"},
			check: func(t *testing.T, cfg *tls.Config) {
				if len(cfg.CipherSuites) != 2 {
					t.Fatalf("expected 2 cipher suites, got %d", len(cfg.CipherSuites))
				}
			},
		},
		{
			name:    "unknown cipher suite",
			opts:    TLSOptions{CipherSuites: "TLS_FAKE_CIPHER"},
			wantErr: true,
		},
		{
			name:    "empty cipher suite names after split",
			opts:    TLSOptions{CipherSuites: ", ,"},
			wantErr: true,
		},
		{
			name: "valid curve X25519",
			opts: TLSOptions{CurvePreferences: "X25519"},
			check: func(t *testing.T, cfg *tls.Config) {
				if len(cfg.CurvePreferences) != 1 {
					t.Fatalf("expected 1 curve, got %d", len(cfg.CurvePreferences))
				}
				if cfg.CurvePreferences[0] != tls.X25519 {
					t.Errorf("expected X25519, got %v", cfg.CurvePreferences[0])
				}
			},
		},
		{
			name: "classic curves",
			opts: TLSOptions{CurvePreferences: "CurveP256,CurveP384,CurveP521"},
			check: func(t *testing.T, cfg *tls.Config) {
				if len(cfg.CurvePreferences) != 3 {
					t.Fatalf("expected 3 curves, got %d", len(cfg.CurvePreferences))
				}
				expected := []tls.CurveID{tls.CurveP256, tls.CurveP384, tls.CurveP521}
				for i, e := range expected {
					if cfg.CurvePreferences[i] != e {
						t.Errorf("curve %d: expected %v, got %v", i, e, cfg.CurvePreferences[i])
					}
				}
			},
		},
		{
			name: "PQC curves",
			opts: TLSOptions{CurvePreferences: "X25519MLKEM768,SecP256r1MLKEM768,SecP384r1MLKEM1024"},
			check: func(t *testing.T, cfg *tls.Config) {
				if len(cfg.CurvePreferences) != 3 {
					t.Fatalf("expected 3 PQC curves, got %d", len(cfg.CurvePreferences))
				}
				expected := []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024}
				for i, e := range expected {
					if cfg.CurvePreferences[i] != e {
						t.Errorf("PQC curve %d: expected %v, got %v", i, e, cfg.CurvePreferences[i])
					}
				}
			},
		},
		{
			name:    "unknown curve",
			opts:    TLSOptions{CurvePreferences: "FakeCurve"},
			wantErr: true,
		},
		{
			name:    "empty curve names after split",
			opts:    TLSOptions{CurvePreferences: ", ,"},
			wantErr: true,
		},
		{
			name: "all options combined",
			opts: TLSOptions{
				MinVersion:       "VersionTLS12",
				CipherSuites:     "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
				CurvePreferences: "X25519,CurveP256",
			},
			check: func(t *testing.T, cfg *tls.Config) {
				if cfg.MinVersion != tls.VersionTLS12 {
					t.Errorf("expected VersionTLS12, got %d", cfg.MinVersion)
				}
				if len(cfg.CipherSuites) != 1 {
					t.Fatalf("expected 1 cipher suite, got %d", len(cfg.CipherSuites))
				}
				if len(cfg.CurvePreferences) != 2 {
					t.Fatalf("expected 2 curves, got %d", len(cfg.CurvePreferences))
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := BuildTLSConfig(tt.opts)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.check != nil {
				tt.check(t, cfg)
			}
		})
	}
}

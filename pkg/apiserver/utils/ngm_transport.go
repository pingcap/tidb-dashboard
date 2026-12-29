// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/pingcap/tidb-dashboard/pkg/utils/topology"
)

// Only an operator-controlled file can authorize a plaintext migration target.
// The production and migration address sets must be disjoint.
type ngmPolicy struct {
	Targets   []string  `json:"targets"`
	CA        string    `json:"ca"`
	ReadCert  string    `json:"read_cert"`
	ReadKey   string    `json:"read_key"`
	WriteCert string    `json:"write_cert"`
	WriteKey  string    `json:"write_key"`
	Legacy    []string  `json:"legacy_addresses"`
	Until     time.Time `json:"legacy_until"`
}

func (n *NgmProxy) configure(path string) error {
	if path == "" {
		path = os.Getenv("TIDB_DASHBOARD_NGM_CONFIG")
	}
	if path == "" {
		return nil
	}
	// Keep policy-file symlinks within the operator-selected directory.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		return err
	}
	var p ngmPolicy
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&p); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid NGM policy")
	}
	for _, address := range slices.Concat(p.Targets, p.Legacy) {
		if !topology.ValidNgMonitoringAddress(address) {
			return errors.New("NGM addresses must use host:port without a URL scheme")
		}
	}
	if len(p.Legacy) > 0 && p.Until.IsZero() {
		return errors.New("legacy NGM addresses require an expiry")
	}
	for _, address := range p.Legacy {
		if slices.Contains(p.Targets, address) {
			return errors.New("ambiguous NGM transport")
		}
	}
	if len(p.Targets) > 0 {
		data, err := os.ReadFile(p.CA)
		if err != nil {
			return err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(data) {
			return errors.New("invalid NGM CA")
		}
		read, err := tls.LoadX509KeyPair(p.ReadCert, p.ReadKey)
		if err != nil {
			return err
		}
		write, err := tls.LoadX509KeyPair(p.WriteCert, p.WriteKey)
		if err != nil {
			return err
		}
		reader, err := x509.ParseCertificate(read.Certificate[0])
		if err != nil {
			return err
		}
		writer, err := x509.ParseCertificate(write.Certificate[0])
		if err != nil {
			return err
		}
		if reader.Subject.CommonName == "" || writer.Subject.CommonName == "" || reader.Subject.CommonName == writer.Subject.CommonName || bytes.Equal(reader.RawSubjectPublicKeyInfo, writer.RawSubjectPublicKeyInfo) {
			return errors.New("NGM read and write identities must differ")
		}
		n.read = n.transport(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{read}})
		n.read.MaxIdleConnsPerHost = 16
		n.write = n.transport(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{write}})
	}
	if len(p.Legacy) > 0 {
		n.legacy = n.transport(nil)
	}
	n.policy = p
	return nil
}

func (n *NgmProxy) transport(cfg *tls.Config) *http.Transport {
	return &http.Transport{
		DialContext:     (&net.Dialer{Timeout: n.timeout, KeepAlive: n.timeout}).DialContext,
		TLSClientConfig: cfg, ForceAttemptHTTP2: true, MaxIdleConns: 100, MaxIdleConnsPerHost: 10,
		IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second,
	}
}

func (n *NgmProxy) closeIdle() {
	for _, tr := range []*http.Transport{n.read, n.write, n.legacy} {
		if tr != nil {
			tr.CloseIdleConnections()
		}
	}
}

func (n *NgmProxy) allowed(t topology.NgMonitoringTopology) bool {
	if t.MTLS {
		return n.read != nil && slices.Contains(n.policy.Targets, t.Address)
	}
	return n.legacy != nil && time.Now().Before(n.policy.Until) && slices.Contains(n.policy.Legacy, t.Address)
}

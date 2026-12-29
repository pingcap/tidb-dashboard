// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package topology

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/pingcap/tidb-dashboard/util/distro"
)

func FetchAlertManagerTopology(ctx context.Context, etcdClient *clientv3.Client) (*AlertManagerInfo, error) {
	i, err := fetchStandardComponentTopology(ctx, "alertmanager", etcdClient)
	if err != nil {
		return nil, err
	}
	if i == nil {
		return nil, nil
	}
	return &AlertManagerInfo{StandardComponentInfo: *i}, nil
}

func FetchGrafanaTopology(ctx context.Context, etcdClient *clientv3.Client) (*GrafanaInfo, error) {
	i, err := fetchStandardComponentTopology(ctx, "grafana", etcdClient)
	if err != nil {
		return nil, err
	}
	if i == nil {
		return nil, nil
	}
	return &GrafanaInfo{StandardComponentInfo: *i}, nil
}

func FetchPrometheusTopology(ctx context.Context, etcdClient *clientv3.Client) (*PrometheusInfo, error) {
	i, err := fetchStandardComponentTopology(ctx, "prometheus", etcdClient)
	if err != nil {
		return nil, err
	}
	if i == nil {
		return nil, nil
	}
	return &PrometheusInfo{StandardComponentInfo: *i}, nil
}

const ngMonitoringKeyPrefix = "/topology/ng-monitoring/"

const ngMonitoringDashboardAuthScheme = "token-v1"

type NgMonitoringTopology struct {
	MTLS               bool
	Address            string
	DashboardAuthToken string
}

type ngMonitoringServerInfo struct {
	Transport     string                     `json:"dashboard_transport"`
	DashboardAuth *ngMonitoringDashboardAuth `json:"dashboard_auth"`
}

type ngMonitoringDashboardAuth struct {
	Scheme string `json:"scheme"`
	Token  string `json:"token"`
}

func FetchNgMonitoringTopology(ctx context.Context, etcdClient *clientv3.Client) (string, error) {
	topology, err := FetchNgMonitoringTopologyInfo(ctx, etcdClient)
	if err != nil || topology == nil {
		return "", err
	}
	return topology.Address, nil
}

// FetchNgMonitoringTopologyInfo returns both the ng-monitoring address and
// optional capabilities advertised by newer ng-monitoring versions. Keeping
// FetchNgMonitoringTopology above preserves compatibility for existing callers.
func FetchNgMonitoringTopologyInfo(ctx context.Context, etcdClient *clientv3.Client) (*NgMonitoringTopology, error) {
	return FetchAllowedNgMonitoring(ctx, etcdClient, nil)
}

// FetchAllowedNgMonitoring selects a target allowed by the local transport
// policy. The topology can advertise capabilities but cannot grant trust.
func FetchAllowedNgMonitoring(ctx context.Context, etcdClient *clientv3.Client, allowed func(NgMonitoringTopology) bool) (*NgMonitoringTopology, error) {
	ctx2, cancel := context.WithTimeout(ctx, defaultFetchTimeout)
	defer cancel()

	resp, err := etcdClient.Get(ctx2, ngMonitoringKeyPrefix, clientv3.WithPrefix())
	if err != nil {
		return nil, ErrEtcdRequestFailed.Wrap(err, "failed to get key %s from %s etcd", ngMonitoringKeyPrefix, distro.R().PD)
	}
	return selectNgMonitoring(resp.Kvs, allowed)
}

func parseNgMonitoringTopology(kvs []*mvccpb.KeyValue) (*NgMonitoringTopology, error) {
	return selectNgMonitoring(kvs, nil)
}

// ValidNgMonitoringAddress keeps policy and discovery on the same host:port format.
func ValidNgMonitoringAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	number, portErr := strconv.ParseUint(port, 10, 16)
	return err == nil && host != "" && !strings.ContainsAny(host, "/?#@% \t\r\n") && portErr == nil && number != 0
}

func selectNgMonitoring(kvs []*mvccpb.KeyValue, allowed func(NgMonitoringTopology) bool) (*NgMonitoringTopology, error) {
	infos := make(map[string][]byte)
	for _, kv := range kvs {
		key := string(kv.Key)
		if strings.HasPrefix(key, ngMonitoringKeyPrefix) && strings.HasSuffix(key, "/info") {
			infos[strings.TrimSuffix(strings.TrimPrefix(key, ngMonitoringKeyPrefix), "/info")] = kv.Value
		}
	}
	var best *NgMonitoringTopology
	var invalid error
	for _, kv := range kvs {
		key := string(kv.Key)
		if !strings.HasPrefix(key, ngMonitoringKeyPrefix) || !strings.HasSuffix(key, "/ttl") {
			continue
		}
		address := strings.TrimSuffix(strings.TrimPrefix(key, ngMonitoringKeyPrefix), "/ttl")
		if !ValidNgMonitoringAddress(address) {
			continue
		}
		raw, hasInfo := infos[address]
		var info ngMonitoringServerInfo
		if hasInfo && (json.Unmarshal(raw, &info) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))) {
			invalid = ErrInvalidTopologyData.New("invalid NgMonitoring info")
			continue
		}
		live, err := ngMonitoringAlive(kv)
		if err != nil {
			invalid = err
			continue
		}
		if !live {
			continue
		}
		target := NgMonitoringTopology{Address: address}
		switch info.Transport {
		case "mtls-v1":
			if info.DashboardAuth != nil {
				invalid = ErrInvalidTopologyData.New("mixed NgMonitoring credentials")
				continue
			}
			target.MTLS = true
		case "":
			if auth := info.DashboardAuth; auth != nil {
				if auth.Scheme != ngMonitoringDashboardAuthScheme || auth.Token == "" {
					invalid = ErrInvalidTopologyData.New("unsupported or incomplete NgMonitoring dashboard authentication info")
					continue
				}
				target.DashboardAuthToken = auth.Token
			}
		default:
			invalid = ErrInvalidTopologyData.New("unsupported NgMonitoring transport")
			continue
		}
		if allowed != nil && !allowed(target) {
			continue
		}
		if best == nil || (target.MTLS && !best.MTLS) || (target.MTLS == best.MTLS && target.Address < best.Address) {
			best = &target
		}
	}
	if best != nil {
		return best, nil
	}
	return nil, invalid
}

// A leased key is present in this etcd snapshot until its lease expires.
// Only unleased compatibility records need a local freshness check.
func ngMonitoringAlive(kv *mvccpb.KeyValue) (bool, error) {
	ns, err := strconv.ParseInt(string(kv.Value), 10, 64)
	if err != nil || ns <= 0 {
		return false, ErrInvalidTopologyData.New("invalid NgMonitoring TTL")
	}
	if kv.Lease != 0 {
		return true, nil
	}
	return time.Since(time.Unix(0, ns)).Abs() <= 90*time.Second, nil
}

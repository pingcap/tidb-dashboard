// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package topology

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/mvccpb"
)

func TestNGMSecureTopology(t *testing.T) {
	entry := func(host string, info string, age time.Duration) []*mvccpb.KeyValue {
		key := ngMonitoringKeyPrefix + host
		return []*mvccpb.KeyValue{{Key: []byte(key + "/info"), Value: []byte(info)}, {Key: []byte(key + "/ttl"), Value: []byte(strconv.FormatInt(time.Now().Add(-age).UnixNano(), 10))}}
	}
	old := entry("old:12020", `{"dashboard_auth":{"scheme":"token-v1","token":"test"}}`, 0)
	secure := entry("new:12020", `{"dashboard_transport":"mtls-v1"}`, 0)
	for _, kvs := range [][]*mvccpb.KeyValue{append(old, secure...), append(secure, old...)} {
		got, err := parseNgMonitoringTopology(kvs)
		require.NoError(t, err)
		require.Equal(t, "new:12020", got.Address)
		require.Empty(t, got.DashboardAuthToken)
	}
	_, err := parseNgMonitoringTopology(entry("new:12020", `{"dashboard_transport":"future"}`, 0))
	require.Error(t, err)
	got, err := parseNgMonitoringTopology(entry("new:12020", `{"dashboard_transport":"mtls-v1"}`, time.Hour))
	require.NoError(t, err)
	require.Nil(t, got)
	for _, info := range []string{`{"dashboard_transport":"mtls-v1","dashboard_auth":{"scheme":"token-v1","token":"test"}}`, `null`, `{`} {
		got, err = selectNgMonitoring(entry("bad:12020", info, 0), func(NgMonitoringTopology) bool { return true })
		require.Error(t, err)
		require.Nil(t, got)
	}
	got, err = selectNgMonitoring(append(old, secure...), func(t NgMonitoringTopology) bool { return t.Address == "old:12020" })
	require.NoError(t, err)
	require.Equal(t, "old:12020", got.Address)
	require.Equal(t, "test", got.DashboardAuthToken)
}

func TestNGMLeaseAndClockSkew(t *testing.T) {
	target := func(host, info string, age time.Duration, lease int64) []*mvccpb.KeyValue {
		prefix := ngMonitoringKeyPrefix + host
		return []*mvccpb.KeyValue{
			{Key: []byte(prefix + "/info"), Value: []byte(info)},
			{Key: []byte(prefix + "/ttl"), Lease: lease, Value: []byte(strconv.FormatInt(time.Now().Add(-age).UnixNano(), 10))},
		}
	}
	old := target("a:12020", `{}`, 5*time.Minute, 0)
	fresh := target("b:12020", `{}`, 0, 0)
	got, err := parseNgMonitoringTopology(append(old, fresh...))
	require.NoError(t, err)
	require.Equal(t, "b:12020", got.Address)
	for _, info := range []string{`{"dashboard_transport":"mtls-v1"}`, `{"dashboard_auth":{"scheme":"token-v1","token":"test"}}`} {
		leased := target("new:12020", info, 5*time.Minute, 99)
		got, err = parseNgMonitoringTopology(leased)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, "new:12020", got.Address)
		if got.MTLS {
			got, err = parseNgMonitoringTopology(append(fresh, leased...))
			require.NoError(t, err)
			require.True(t, got.MTLS)
		}
		got, err = parseNgMonitoringTopology(leased[:1])
		require.NoError(t, err)
		require.Nil(t, got)
		leased[1].Value = []byte("invalid")
		_, err = parseNgMonitoringTopology(leased)
		require.Error(t, err)
	}
}

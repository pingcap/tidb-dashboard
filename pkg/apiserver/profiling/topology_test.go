// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/httpc"
	"github.com/pingcap/tidb-dashboard/pkg/pd"
)

func TestValidateManualTargets(t *testing.T) {
	registered := model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379}
	unknown := registered
	unknown.IP = "other.local"
	wrongPort := registered
	wrongPort.Port = 2380
	invalidPort := registered
	invalidPort.Port = 0
	unsupported := registered
	unsupported.Kind = "prometheus"
	invalidHost := registered
	invalidHost.IP = "bad/host"
	lookupFailure := errors.New("topology unavailable")
	registeredEndpoints := map[profilingEndpoint]struct{}{{Host: "pd.local", Port: 2379}: {}}
	testCases := []struct {
		name         string
		targets      []model.RequestTargetNode
		endpoints    map[profilingEndpoint]struct{}
		lookupErr    error
		wantError    bool
		wantCalls    int
		wantWarnings int
	}{
		{name: "registered target", targets: []model.RequestTargetNode{registered}, endpoints: registeredEndpoints, wantCalls: 1},
		{name: "reuse same kind", targets: []model.RequestTargetNode{registered, registered}, endpoints: registeredEndpoints, wantCalls: 1},
		{name: "unknown host", targets: []model.RequestTargetNode{unknown}, endpoints: registeredEndpoints, wantCalls: 1, wantError: true},
		{name: "wrong port", targets: []model.RequestTargetNode{wrongPort}, endpoints: registeredEndpoints, wantCalls: 1, wantError: true},
		{name: "empty topology", targets: []model.RequestTargetNode{registered}, endpoints: map[profilingEndpoint]struct{}{}, wantCalls: 1, wantError: true},
		{name: "nil successful topology", targets: []model.RequestTargetNode{registered}, wantCalls: 1, wantError: true},
		{name: "lookup failure permits targets", targets: []model.RequestTargetNode{unknown, registered}, lookupErr: lookupFailure, wantCalls: 1, wantWarnings: 1},
		{name: "invalid host never allowed", targets: []model.RequestTargetNode{invalidHost}, lookupErr: lookupFailure, wantError: true},
		{name: "invalid port never allowed", targets: []model.RequestTargetNode{invalidPort}, lookupErr: lookupFailure, wantError: true},
		{name: "unsupported kind never allowed", targets: []model.RequestTargetNode{registered, unsupported}, lookupErr: lookupFailure, wantError: true},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			core, observed := observer.New(zap.WarnLevel)
			calls := 0
			lookup := func(ctx context.Context, kind model.NodeKind) (map[profilingEndpoint]struct{}, error) {
				calls++
				require.Equal(t, model.NodeKindPD, kind)
				deadline, ok := ctx.Deadline()
				require.True(t, ok)
				require.LessOrEqual(t, time.Until(deadline), profilingTopologyTimeout)
				return testCase.endpoints, testCase.lookupErr
			}
			err := validateManualTargets(context.Background(), testCase.targets, lookup, zap.New(core))
			if testCase.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, testCase.wantCalls, calls)
			require.Equal(t, testCase.wantWarnings, observed.Len())
			if observed.Len() > 0 {
				entry := observed.All()[0]
				require.Contains(t, entry.Message, "Allowing diagnostic targets")
				require.Equal(t, "pd", entry.ContextMap()["kind"])
				require.Equal(t, lookupFailure.Error(), entry.ContextMap()["error"])
				require.Contains(t, entry.ContextMap(), "targets")
				require.Contains(t, entry.ContextMap(), "topologyQueryTimeout")
			}
		})
	}
}

func TestValidateManualTargetsFailureDoesNotDisableOtherKinds(t *testing.T) {
	targets := []model.RequestTargetNode{
		{Kind: model.NodeKindTiDB, IP: "db.local", Port: 10080},
		{Kind: model.NodeKindPD, IP: "other.local", Port: 2379},
	}
	lookup := func(_ context.Context, kind model.NodeKind) (map[profilingEndpoint]struct{}, error) {
		if kind == model.NodeKindTiDB {
			return nil, errors.New("etcd unavailable")
		}
		return map[profilingEndpoint]struct{}{{Host: "pd.local", Port: 2379}: {}}, nil
	}
	err := validateManualTargets(context.Background(), targets, lookup, zap.NewNop())
	require.ErrorContains(t, err, "other.local:2379")
}

func TestValidateManualTargetsSharesTimeoutAcrossKinds(t *testing.T) {
	targets := []model.RequestTargetNode{
		{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379},
		{Kind: model.NodeKindTiDB, IP: "db.local", Port: 10080},
		{Kind: model.NodeKindPD, IP: "another.local", Port: 2379},
	}
	calls := 0
	lookup := func(ctx context.Context, _ model.NodeKind) (map[profilingEndpoint]struct{}, error) {
		calls++
		<-ctx.Done()
		return nil, ctx.Err()
	}
	core, observed := observer.New(zap.WarnLevel)
	started := time.Now()
	require.NoError(t, validateManualTargets(context.Background(), targets, lookup, zap.New(core)))
	require.Less(t, time.Since(started), 2*profilingTopologyTimeout)
	require.Equal(t, 1, calls)
	require.Equal(t, 2, observed.Len())
}

func TestValidateManualTargetsHonorsCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lookup := func(ctx context.Context, _ model.NodeKind) (map[profilingEndpoint]struct{}, error) {
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	core, observed := observer.New(zap.WarnLevel)
	err := validateManualTargets(ctx, []model.RequestTargetNode{{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379}}, lookup, zap.New(core))
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, observed.Len())
}

func TestValidateManualTargetsKeepsCachedChecksAfterLookupTimeout(t *testing.T) {
	targets := []model.RequestTargetNode{
		{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379},
		{Kind: model.NodeKindTiDB, IP: "db.local", Port: 10080},
		{Kind: model.NodeKindPD, IP: "other.local", Port: 2379},
	}
	calls := 0
	lookup := func(ctx context.Context, kind model.NodeKind) (map[profilingEndpoint]struct{}, error) {
		calls++
		if kind == model.NodeKindPD {
			return map[profilingEndpoint]struct{}{{Host: "pd.local", Port: 2379}: {}}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	core, observed := observer.New(zap.WarnLevel)
	err := validateManualTargets(context.Background(), targets, lookup, zap.New(core))
	require.ErrorContains(t, err, "other.local:2379")
	require.Equal(t, 2, calls)
	require.Equal(t, 1, observed.Len())
}

func TestValidateManualTargetsHonorsCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	lookup := func(ctx context.Context, _ model.NodeKind) (map[profilingEndpoint]struct{}, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	core, observed := observer.New(zap.WarnLevel)
	err := validateManualTargets(ctx, []model.RequestTargetNode{{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379}}, lookup, zap.New(core))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Zero(t, observed.Len())
}

type profilingTopologyKV struct {
	clientv3.KV
	entries []*mvccpb.KeyValue
}

func (kv *profilingTopologyKV) Get(ctx context.Context, key string, _ ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	response := &clientv3.GetResponse{}
	for _, entry := range kv.entries {
		if strings.HasPrefix(string(entry.Key), key) {
			response.Kvs = append(response.Kvs, entry)
		}
	}
	response.Count = int64(len(response.Kvs))
	return response, nil
}

func newProfilingTopologyService(t *testing.T, handler http.HandlerFunc) *Service {
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	lifecycle := fxtest.NewLifecycle(t)
	cfg := &config.Config{PDEndPoint: server.URL}
	return &Service{
		params:       ServiceParams{PDClient: pd.NewPDClient(lifecycle, httpc.NewHTTPClient(lifecycle, cfg), cfg)},
		lifecycleCtx: context.Background(),
	}
}

func TestFetchProfilingTopologyMatchesUIEndpoints(t *testing.T) {
	service := newProfilingTopologyService(t, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/pd/api/v1/members":
			_, _ = writer.Write([]byte(`{"members":[{"client_urls":["http://pd.local:2379","http://alternate.local:2379"]},{"client_urls":["http://[::1]:2379"]}]}`))
		case "/pd/api/v1/stores":
			_, _ = writer.Write([]byte(`{"count":2,"stores":[{"store":{"address":"kv.local:20160","status_address":"status.kv.local:20180","state_name":"Down"}},{"store":{"address":"flash.local:3930","status_address":"flash.local:20292","labels":[{"key":"engine","value":"tiflash"}]}}]}`))
		case "/pd/api/v2/ms/members/tso":
			_, _ = writer.Write([]byte(`[{"service-addr":"http://tso.local:3379"}]`))
		case "/pd/api/v2/ms/members/scheduling":
			_, _ = writer.Write([]byte(`[{"service-addr":"http://scheduling.local:3378"}]`))
		default:
			t.Errorf("unexpected topology request: %s", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
		}
	})
	service.params.EtcdClient = &clientv3.Client{KV: &profilingTopologyKV{entries: []*mvccpb.KeyValue{
		{Key: []byte("/topology/tidb/db.local:4000/info"), Value: []byte(`{"status_port":10080}`)},
		{Key: []byte("/topology/tidb/db.local:4000/ttl"), Value: []byte(strconv.FormatInt(time.Now().UnixNano(), 10))},
		{Key: []byte("/topology/ticdc/default/capture"), Value: []byte(`{"address":"cdc.local:8300"}`)},
		{Key: []byte("/topology/tiproxy/proxy.local:6000/info"), Value: []byte(`{"ip":"proxy.local","port":"6000","status_port":"3080"}`)},
	}}}
	testCases := []struct {
		kind        model.NodeKind
		host        string
		port        int
		servicePort int
	}{
		{kind: model.NodeKindTiDB, host: "db.local", port: 10080, servicePort: 4000},
		{kind: model.NodeKindTiKV, host: "kv.local", port: 20180, servicePort: 20160},
		{kind: model.NodeKindTiFlash, host: "flash.local", port: 20292, servicePort: 3930},
		{kind: model.NodeKindPD, host: "pd.local", port: 2379},
		{kind: model.NodeKindTiCDC, host: "cdc.local", port: 8300},
		{kind: model.NodeKindTiProxy, host: "proxy.local", port: 3080, servicePort: 6000},
		{kind: model.NodeKindTSO, host: "tso.local", port: 3379},
		{kind: model.NodeKindScheduling, host: "scheduling.local", port: 3378},
	}
	for _, testCase := range testCases {
		t.Run(string(testCase.kind), func(t *testing.T) {
			endpoints, err := service.fetchProfilingTopology(context.Background(), testCase.kind)
			require.NoError(t, err)
			require.Contains(t, endpoints, profilingEndpoint{Host: testCase.host, Port: testCase.port})
			if testCase.servicePort != 0 {
				require.NotContains(t, endpoints, profilingEndpoint{Host: testCase.host, Port: testCase.servicePort})
			}
			if testCase.kind == model.NodeKindPD {
				require.Contains(t, endpoints, profilingEndpoint{Host: "::1", Port: 2379})
				require.NotContains(t, endpoints, profilingEndpoint{Host: "alternate.local", Port: 2379})
			}
			if testCase.kind == model.NodeKindTiKV {
				require.NotContains(t, endpoints, profilingEndpoint{Host: "status.kv.local", Port: 20180})
				require.NotContains(t, endpoints, profilingEndpoint{Host: "flash.local", Port: 20292})
			}
			logEndpoints, err := utils.FetchDiagnosticTopology(context.Background(), service.params.PDClient, service.params.EtcdClient, testCase.kind, false)
			require.NoError(t, err)
			logPort := testCase.port
			if testCase.kind == model.NodeKindTiKV || testCase.kind == model.NodeKindTiFlash {
				logPort = testCase.servicePort
				require.NotContains(t, logEndpoints, profilingEndpoint{Host: testCase.host, Port: testCase.port})
			}
			require.Contains(t, logEndpoints, profilingEndpoint{Host: testCase.host, Port: logPort})
		})
	}
}

func TestFetchProfilingTopologyHonorsRequestDeadline(t *testing.T) {
	service := newProfilingTopologyService(t, func(_ http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := service.fetchProfilingTopology(ctx, model.NodeKindPD)
	require.Error(t, err)
	require.Less(t, time.Since(started), time.Second)
}

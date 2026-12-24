// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
)

func TestValidateDiagnosticTargetsChecksEachKindOnce(test *testing.T) {
	kinds := []model.NodeKind{
		model.NodeKindTiDB, model.NodeKindTiKV, model.NodeKindPD, model.NodeKindTiFlash,
		model.NodeKindTiCDC, model.NodeKindTiProxy, model.NodeKindTSO, model.NodeKindScheduling,
	}
	for _, unavailable := range []bool{false, true} {
		name := "registered endpoints"
		if unavailable {
			name = "discovery unavailable"
		}
		test.Run(name, func(test *testing.T) {
			targets := make([]model.RequestTargetNode, 0, len(kinds)*3)
			for index, kind := range kinds {
				for _, host := range []string{"node.local", "2001:db8::1", "fe80::1%eth0"} {
					targets = append(targets, model.RequestTargetNode{Kind: kind, IP: host, Port: 20000 + index})
				}
			}
			calls := make(map[model.NodeKind]int)
			lookupFailure := errors.New("topology unavailable")
			lookup := func(_ context.Context, kind model.NodeKind) (map[DiagnosticEndpoint]struct{}, error) {
				calls[kind]++
				if unavailable {
					return nil, lookupFailure
				}
				endpoints := make(map[DiagnosticEndpoint]struct{})
				for _, target := range targets {
					if target.Kind == kind {
						endpoints[DiagnosticEndpoint{Host: target.IP, Port: target.Port}] = struct{}{}
					}
				}
				return endpoints, nil
			}
			core, observed := observer.New(zap.WarnLevel)
			require.NoError(test, ValidateDiagnosticTargets(context.Background(), targets, lookup, zap.New(core)))
			require.Len(test, calls, len(kinds))
			for _, kind := range kinds {
				require.Equal(test, 1, calls[kind], "kind %s", kind)
				warnings := observed.FilterField(zap.String("kind", string(kind)))
				if unavailable {
					require.Equal(test, 1, warnings.Len(), "kind %s", kind)
					require.Equal(test, lookupFailure.Error(), warnings.All()[0].ContextMap()["error"])
				} else {
					require.Zero(test, warnings.Len(), "kind %s", kind)
				}
			}
		})
	}
}

func TestValidateDiagnosticTargetsRejectsInvalidBatchBeforeLookup(test *testing.T) {
	registered := model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379}
	for _, testCase := range []struct {
		name   string
		target model.RequestTargetNode
	}{
		{name: "unsupported kind", target: model.RequestTargetNode{Kind: "prometheus", IP: "pd.local", Port: 2379}},
		{name: "empty host", target: model.RequestTargetNode{Kind: model.NodeKindPD, Port: 2379}},
		{name: "host with scheme", target: model.RequestTargetNode{Kind: model.NodeKindPD, IP: "http://pd.local", Port: 2379}},
		{name: "host with path", target: model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local/debug", Port: 2379}},
		{name: "negative port", target: model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local", Port: -1}},
		{name: "zero port", target: model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local"}},
		{name: "port out of range", target: model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local", Port: 65536}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			calls := 0
			lookup := func(context.Context, model.NodeKind) (map[DiagnosticEndpoint]struct{}, error) {
				calls++
				return nil, errors.New("topology unavailable")
			}
			core, observed := observer.New(zap.WarnLevel)
			err := ValidateDiagnosticTargets(context.Background(), []model.RequestTargetNode{registered, testCase.target}, lookup, zap.New(core))
			require.Error(test, err)
			require.Zero(test, calls)
			require.Zero(test, observed.Len())
		})
	}
}

func TestValidateDiagnosticTargetsRefreshesTopologyBetweenRequests(test *testing.T) {
	oldTarget := model.RequestTargetNode{Kind: model.NodeKindPD, IP: "old.local", Port: 2379}
	newTarget := model.RequestTargetNode{Kind: model.NodeKindPD, IP: "new.local", Port: 2379}
	endpoints := map[DiagnosticEndpoint]struct{}{{Host: oldTarget.IP, Port: oldTarget.Port}: {}}
	calls := 0
	lookup := func(context.Context, model.NodeKind) (map[DiagnosticEndpoint]struct{}, error) {
		calls++
		return endpoints, nil
	}
	validate := func(target model.RequestTargetNode) error {
		return ValidateDiagnosticTargets(context.Background(), []model.RequestTargetNode{target}, lookup, zap.NewNop())
	}
	require.NoError(test, validate(oldTarget))
	require.Error(test, validate(newTarget))
	endpoints = map[DiagnosticEndpoint]struct{}{{Host: newTarget.IP, Port: newTarget.Port}: {}}
	require.NoError(test, validate(newTarget))
	require.Error(test, validate(oldTarget))
	require.Equal(test, 4, calls)
}

func TestValidateDiagnosticTargetsRejectsCanceledRequestBeforeLookup(test *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	lookup := func(context.Context, model.NodeKind) (map[DiagnosticEndpoint]struct{}, error) {
		calls++
		return nil, errors.New("topology unavailable")
	}
	core, observed := observer.New(zap.WarnLevel)
	targets := []model.RequestTargetNode{{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379}}
	require.ErrorIs(test, ValidateDiagnosticTargets(ctx, targets, lookup, zap.New(core)), context.Canceled)
	require.Zero(test, calls)
	require.Zero(test, observed.Len())
}

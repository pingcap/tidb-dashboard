// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"

	"go.uber.org/zap"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
)

const profilingTopologyTimeout = utils.DiagnosticTopologyTimeout

type profilingEndpoint = utils.DiagnosticEndpoint

type profilingTopologyLookup = utils.DiagnosticTopologyLookup

func validateManualTargets(ctx context.Context, targets []model.RequestTargetNode, lookup profilingTopologyLookup, logger *zap.Logger) error {
	return utils.ValidateDiagnosticTargets(ctx, targets, lookup, logger)
}

func (s *Service) fetchProfilingTopology(ctx context.Context, kind model.NodeKind) (map[profilingEndpoint]struct{}, error) {
	return utils.FetchDiagnosticTopology(ctx, s.params.PDClient, s.params.EtcdClient, kind, true)
}

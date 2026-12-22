// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"

	"go.uber.org/zap"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/pkg/utils/topology"
	"github.com/pingcap/tidb-dashboard/util/netutil"
)

const profilingTopologyTimeout = 2 * time.Second

type profilingEndpoint struct {
	host string
	port int
}

type profilingTopologyLookup func(context.Context, model.NodeKind) (map[profilingEndpoint]struct{}, error)

func validateManualTargets(ctx context.Context, targets []model.RequestTargetNode, lookup profilingTopologyLookup, logger *zap.Logger) error {
	if err := validateTargets(targets); err != nil {
		return err
	}
	requested := make(map[model.NodeKind][]string)
	for _, target := range targets {
		switch target.Kind {
		case model.NodeKindTiDB, model.NodeKindTiKV, model.NodeKindPD, model.NodeKindTiFlash,
			model.NodeKindTiCDC, model.NodeKindTiProxy, model.NodeKindTSO, model.NodeKindScheduling:
		default:
			return ErrInvalidTarget.New("unsupported profiling node kind %q", target.Kind)
		}
		requested[target.Kind] = append(requested[target.Kind], net.JoinHostPort(target.IP, strconv.Itoa(target.Port)))
	}

	queryCtx, cancel := context.WithTimeout(ctx, profilingTopologyTimeout)
	defer cancel()
	checked := make(map[model.NodeKind]map[profilingEndpoint]struct{})
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		endpoints, ok := checked[target.Kind]
		if !ok {
			var err error
			if err = queryCtx.Err(); err == nil {
				endpoints, err = lookup(queryCtx, target.Kind)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				logger.Warn("Allowing manual profiling without topology validation because topology lookup failed",
					zap.String("kind", string(target.Kind)),
					zap.Strings("targets", requested[target.Kind]),
					zap.Duration("topologyQueryTimeout", profilingTopologyTimeout),
					zap.Error(err))
				checked[target.Kind] = nil
				continue
			}
			if endpoints == nil {
				endpoints = make(map[profilingEndpoint]struct{})
			}
			checked[target.Kind] = endpoints
		}
		if endpoints == nil {
			continue
		}
		if _, ok := endpoints[profilingEndpoint{host: target.IP, port: target.Port}]; !ok {
			return ErrInvalidTarget.New("profiling target %s (%s) is not present at this status endpoint in the current cluster topology; refresh the instance list and retry",
				net.JoinHostPort(target.IP, strconv.Itoa(target.Port)), target.Kind)
		}
	}
	return nil
}

func (s *Service) fetchProfilingTopology(ctx context.Context, kind model.NodeKind) (map[profilingEndpoint]struct{}, error) {
	endpoints := make(map[profilingEndpoint]struct{})
	addEndpoint := func(host string, port uint) {
		endpoints[profilingEndpoint{host: host, port: int(port)}] = struct{}{}
	}
	pdClient := s.params.PDClient.WithContext(ctx).WithTimeout(profilingTopologyTimeout)
	switch kind {
	case model.NodeKindTiDB:
		nodes, err := topology.FetchTiDBTopology(ctx, s.params.EtcdClient)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			addEndpoint(node.IP, node.StatusPort)
		}
	case model.NodeKindTiKV, model.NodeKindTiFlash:
		tikvNodes, tiflashNodes, err := topology.FetchStoreTopology(pdClient)
		if err != nil {
			return nil, err
		}
		nodes := tikvNodes
		if kind == model.NodeKindTiFlash {
			nodes = tiflashNodes
		}
		for _, node := range nodes {
			addEndpoint(node.IP, node.StatusPort)
		}
	case model.NodeKindPD:
		data, err := pdClient.SendGetRequest("/members")
		if err != nil {
			return nil, err
		}
		var response struct {
			Members []struct {
				ClientURLs []string `json:"client_urls"`
			} `json:"members"`
		}
		if err := json.Unmarshal(data, &response); err != nil {
			return nil, err
		}
		for _, member := range response.Members {
			if len(member.ClientURLs) == 0 {
				return nil, fmt.Errorf("PD member has no client URLs")
			}
			host, port, err := netutil.ParseHostAndPortFromAddressURL(member.ClientURLs[0])
			if err != nil {
				return nil, err
			}
			addEndpoint(host, port)
		}
	case model.NodeKindTiCDC:
		nodes, err := topology.FetchTiCDCTopology(ctx, s.params.EtcdClient)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			addEndpoint(node.IP, node.StatusPort)
		}
	case model.NodeKindTiProxy:
		nodes, err := topology.FetchTiProxyTopology(ctx, s.params.EtcdClient)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			addEndpoint(node.IP, node.StatusPort)
		}
	case model.NodeKindTSO:
		nodes, err := topology.FetchTSOTopology(ctx, pdClient)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			addEndpoint(node.IP, node.Port)
		}
	case model.NodeKindScheduling:
		nodes, err := topology.FetchSchedulingTopology(ctx, pdClient)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			addEndpoint(node.IP, node.Port)
		}
	default:
		return nil, ErrInvalidTarget.New("unsupported profiling node kind %q", kind)
	}
	return endpoints, nil
}

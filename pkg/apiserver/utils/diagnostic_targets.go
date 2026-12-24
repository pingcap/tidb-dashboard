// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/pkg/pd"
	"github.com/pingcap/tidb-dashboard/pkg/utils/topology"
	"github.com/pingcap/tidb-dashboard/util/netutil"
)

const DiagnosticTopologyTimeout = 2 * time.Second

type DiagnosticEndpoint struct {
	Host string
	Port int
}

type DiagnosticTopologyLookup func(context.Context, model.NodeKind) (map[DiagnosticEndpoint]struct{}, error)

func ValidateDiagnosticTargets(ctx context.Context, targets []model.RequestTargetNode, lookup DiagnosticTopologyLookup, logger *zap.Logger) error {
	requested := make(map[model.NodeKind][]string)
	for _, target := range targets {
		if err := target.Validate(); err != nil {
			return err
		}
		switch target.Kind {
		case model.NodeKindTiDB, model.NodeKindTiKV, model.NodeKindPD, model.NodeKindTiFlash,
			model.NodeKindTiCDC, model.NodeKindTiProxy, model.NodeKindTSO, model.NodeKindScheduling:
		default:
			return fmt.Errorf("unsupported diagnostic node kind %q", target.Kind)
		}
		requested[target.Kind] = append(requested[target.Kind], net.JoinHostPort(target.IP, strconv.Itoa(target.Port)))
	}

	queryCtx, cancel := context.WithTimeout(ctx, DiagnosticTopologyTimeout)
	defer cancel()
	checked := make(map[model.NodeKind]map[DiagnosticEndpoint]struct{})
	failedKinds := make(map[model.NodeKind]bool)
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		if failedKinds[target.Kind] {
			continue
		}
		endpoints, ok := checked[target.Kind]
		if !ok {
			lookupErr := queryCtx.Err()
			if lookupErr == nil {
				endpoints, lookupErr = lookup(queryCtx, target.Kind)
				if lookupErr == nil {
					lookupErr = queryCtx.Err()
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if lookupErr != nil {
				logger.Warn("Allowing diagnostic targets because topology lookup failed",
					zap.String("kind", string(target.Kind)),
					zap.Strings("targets", requested[target.Kind]),
					zap.Duration("topologyQueryTimeout", DiagnosticTopologyTimeout),
					zap.Error(lookupErr))
				failedKinds[target.Kind] = true
				continue
			}
			checked[target.Kind] = endpoints
		}
		if _, ok := endpoints[DiagnosticEndpoint{Host: target.IP, Port: target.Port}]; !ok {
			return fmt.Errorf("diagnostic target %s (%s) is not present at this endpoint in the current cluster topology; refresh the instance list and retry",
				net.JoinHostPort(target.IP, strconv.Itoa(target.Port)), target.Kind)
		}
	}
	return nil
}

func FetchDiagnosticTopology(ctx context.Context, pdClient *pd.Client, etcdClient *clientv3.Client, kind model.NodeKind, profiling bool) (map[DiagnosticEndpoint]struct{}, error) {
	endpoints := make(map[DiagnosticEndpoint]struct{})
	addEndpoint := func(host string, port uint) {
		endpoints[DiagnosticEndpoint{Host: host, Port: int(port)}] = struct{}{}
	}
	pdClient = pdClient.WithContext(ctx).WithTimeout(DiagnosticTopologyTimeout)
	switch kind {
	case model.NodeKindTiDB:
		nodes, err := topology.FetchTiDBTopology(ctx, etcdClient)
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
			port := node.Port
			if profiling {
				port = node.StatusPort
			}
			addEndpoint(node.IP, port)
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
		nodes, err := topology.FetchTiCDCTopology(ctx, etcdClient)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			port := node.Port
			if profiling {
				port = node.StatusPort
			}
			addEndpoint(node.IP, port)
		}
	case model.NodeKindTiProxy:
		nodes, err := topology.FetchTiProxyTopology(ctx, etcdClient)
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
		return nil, fmt.Errorf("unsupported diagnostic node kind %q", kind)
	}
	return endpoints, nil
}

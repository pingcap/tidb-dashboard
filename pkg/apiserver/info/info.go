// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package info

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/Masterminds/semver"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/dbstore"
	"github.com/pingcap/tidb-dashboard/pkg/tidb"
	"github.com/pingcap/tidb-dashboard/pkg/utils/topology"
	"github.com/pingcap/tidb-dashboard/pkg/utils/version"
	"github.com/pingcap/tidb-dashboard/util/featureflag"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

type ServiceParams struct {
	fx.In
	EtcdClient   *clientv3.Client
	Config       *config.Config
	LocalStore   *dbstore.DB
	TiDBClient   *tidb.Client
	FeatureFlags *featureflag.Registry
}

type Service struct {
	params       ServiceParams
	lifecycleCtx context.Context
}

func NewService(lc fx.Lifecycle, p ServiceParams) *Service {
	s := &Service{params: p}

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			s.lifecycleCtx = ctx
			return nil
		},
	})

	return s
}

func RegisterRouter(r *gin.RouterGroup, auth *user.AuthService, s *Service) {
	endpoint := r.Group("/info")
	endpoint.GET("/info", s.infoHandler)
	endpoint.Use(auth.MWAuthRequired())
	endpoint.GET("/whoami", s.WhoamiHandler)

	endpoint.Use(utils.MWConnectTiDB(s.params.TiDBClient))
	endpoint.GET("/databases", s.databasesHandler)
	endpoint.GET("/tables", s.tablesHandler)
}

type InfoResponse struct { // nolint
	Version            *version.Info  `json:"version"`
	EnableTelemetry    bool           `json:"enable_telemetry"`
	EnableExperimental bool           `json:"enable_experimental"`
	EnableLogSearch    bool           `json:"enable_log_search"`
	SupportedFeatures  []string       `json:"supported_features"`
	NgmState           utils.NgmState `json:"ngm_state"`
}

// @ID infoGet
// @Summary Get information about this TiDB Dashboard
// @Success 200 {object} InfoResponse
// @Router /info/info [get]
// @Security JwtAuth
// @Failure 401 {object} rest.ErrorResponse
func (s *Service) infoHandler(c *gin.Context) {
	// Checking ngm deployments
	// drop "-alpha-xxx" suffix
	versionWithoutSuffix := strings.Split(s.params.Config.FeatureVersion, "-")[0]
	v, err := semver.NewVersion(versionWithoutSuffix)
	if err != nil {
		rest.Error(c, err)
		return
	}
	constraint, err := semver.NewConstraint(">= v5.4.0")
	if err != nil {
		rest.Error(c, err)
		return
	}

	ngmState := utils.NgmStateNotSupported
	if constraint.Check(v) {
		ngmState = utils.NgmStateNotStarted
		addr, err := topology.FetchNgMonitoringTopology(s.lifecycleCtx, s.params.EtcdClient)
		if err == nil && addr != "" {
			ngmState = utils.NgmStateStarted
		}
	}

	resp := InfoResponse{
		Version:            version.GetInfo(),
		EnableTelemetry:    s.params.Config.EnableTelemetry,
		EnableExperimental: s.params.Config.EnableExperimental,
		EnableLogSearch:    s.params.Config.EnableLogSearch,
		SupportedFeatures:  s.params.FeatureFlags.SupportedFeatures(),
		NgmState:           ngmState,
	}
	c.JSON(http.StatusOK, resp)
}

type WhoAmIResponse struct {
	DisplayName  string `json:"display_name"`
	IsShareable  bool   `json:"is_shareable"`
	IsWriteable  bool   `json:"is_writeable"`
	CanManageSSO bool   `json:"can_manage_sso"`
}

// @ID infoWhoami
// @Summary Get information about current session
// @Success 200 {object} WhoAmIResponse
// @Router /info/whoami [get]
// @Security JwtAuth
// @Failure 401 {object} rest.ErrorResponse
func (s *Service) WhoamiHandler(c *gin.Context) {
	sessionUser := utils.GetSession(c)
	resp := WhoAmIResponse{
		DisplayName:  sessionUser.DisplayName,
		IsShareable:  sessionUser.IsShareable,
		IsWriteable:  sessionUser.IsWriteable,
		CanManageSSO: sessionUser.CanManageSSO(),
	}
	c.JSON(http.StatusOK, resp)
}

// @ID infoListDatabases
// @Summary List all databases
// @Success 200 {object} []string
// @Router /info/databases [get]
// @Security JwtAuth
// @Failure 401 {object} rest.ErrorResponse
func (s *Service) databasesHandler(c *gin.Context) {
	type databaseSchemas struct {
		Databases string `gorm:"column:Database"`
	}
	var result []databaseSchemas
	db := utils.GetTiDBConnection(c)
	err := db.Raw("SHOW DATABASES").Scan(&result).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	strs := []string{}
	for _, v := range result {
		strs = append(strs, strings.ToLower(v.Databases))
	}
	sort.Strings(strs)
	c.JSON(http.StatusOK, strs)
}

type tableSchema struct {
	TableName string `gorm:"column:TABLE_NAME" json:"table_name"`
	TableID   string `gorm:"column:TIDB_TABLE_ID" json:"table_id"`
}

// @ID infoListTables
// @Summary List tables by database name
// @Success 200 {object} []tableSchema
// @Router /info/tables [get]
// @Param database_name query string false "Database name"
// @Security JwtAuth
// @Failure 401 {object} rest.ErrorResponse
func (s *Service) tablesHandler(c *gin.Context) {
	var result []tableSchema
	db := utils.GetTiDBConnection(c)
	tx := db.Select([]string{"TABLE_NAME", "TIDB_TABLE_ID"}).Table("INFORMATION_SCHEMA.TABLES")
	databaseName := c.Query("database_name")

	if databaseName != "" {
		tx = tx.Where("LOWER(TABLE_SCHEMA) = ?", strings.ToLower(databaseName))
	}

	err := tx.Order("TABLE_NAME").Scan(&result).Error
	if err != nil {
		rest.Error(c, err)
		return
	}

	result = lo.Map(result, func(item tableSchema, _ int) tableSchema {
		item.TableName = strings.ToLower(item.TableName)
		return item
	})
	c.JSON(http.StatusOK, result)
}

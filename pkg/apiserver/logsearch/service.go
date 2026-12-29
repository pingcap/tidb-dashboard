// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package logsearch

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pingcap/log"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/dbstore"
	"github.com/pingcap/tidb-dashboard/pkg/pd"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

const downloadTokenTTL = 15 * time.Minute

type Service struct {
	// FIXME: Use fx.In
	lifecycleCtx context.Context

	config            *config.Config
	logStoreDirectory string
	db                *dbstore.DB
	scheduler         *Scheduler
	pdClient          *pd.Client
	etcdClient        *clientv3.Client
}

func NewService(lc fx.Lifecycle, config *config.Config, db *dbstore.DB, pdClient *pd.Client, etcdClient *clientv3.Client) *Service {
	dir := config.TempDir
	if dir == "" {
		// Keep the default directory stable across restarts so persisted task
		// groups can be cleaned up safely after the service is restarted.
		dir = filepath.Join(config.DataDir, "logs")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		log.Fatal("Failed to resolve directory for storing logs", zap.Error(err))
	}
	err = autoMigrate(db)
	if err != nil {
		log.Fatal("Failed to initialize database", zap.Error(err))
	}
	cleanupAllTasks(db, dir)

	service := &Service{
		config:            config,
		logStoreDirectory: dir,
		db:                db,
		scheduler:         nil, // will be filled after scheduler is created
		pdClient:          pdClient,
		etcdClient:        etcdClient,
	}
	scheduler := NewScheduler(service)
	service.scheduler = scheduler

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			service.lifecycleCtx = ctx
			return nil
		},
	})

	return service
}

func RegisterRouter(r *gin.RouterGroup, auth *user.AuthService, s *Service) {
	endpoint := r.Group("/logs")
	{
		endpoint.GET("/download", s.DownloadLogs)
		endpoint.Use(auth.MWAuthRequired())
		{
			endpoint.GET("/download/acquire_token", s.GetDownloadToken)
			endpoint.PUT("/taskgroup", user.AuditAction("logsearch.create"), auth.MWRequireWritePriv(), s.CreateTaskGroup)
			endpoint.GET("/taskgroups", s.GetAllTaskGroups)
			endpoint.GET("/taskgroups/:id", s.GetTaskGroup)
			endpoint.GET("/taskgroups/:id/preview", s.GetTaskGroupPreview)
			endpoint.POST("/taskgroups/:id/retry", user.AuditAction("logsearch.retry"), auth.MWRequireWritePriv(), s.RetryTask)
			endpoint.POST("/taskgroups/:id/cancel", user.AuditAction("logsearch.cancel"), auth.MWRequireWritePriv(), s.CancelTask)
			endpoint.DELETE("/taskgroups/:id", user.AuditAction("logsearch.delete"), auth.MWRequireWritePriv(), s.DeleteTaskGroup)
		}
	}
}

type CreateTaskGroupRequest struct {
	Request SearchLogRequest          `json:"request" binding:"required"`
	Targets []model.RequestTargetNode `json:"targets" binding:"required"`
}

type TaskGroupResponse struct {
	TaskGroup TaskGroupModel `json:"task_group"`
	Tasks     []*TaskModel   `json:"tasks"`
}

// @Summary Create and run a new log search task group
// @Param request body CreateTaskGroupRequest true "Request body"
// @Security JwtAuth
// @Success 200 {object} TaskGroupResponse
// @Failure 400 {object} rest.ErrorResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/taskgroup [put]
func (s *Service) CreateTaskGroup(c *gin.Context) {
	var req CreateTaskGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}
	if len(req.Targets) == 0 {
		rest.Error(c, rest.ErrBadRequest.New("Expect at least 1 target"))
		return
	}
	if err := req.Request.Validate(); err != nil {
		rest.Error(c, rest.ErrBadRequest.WrapWithNoMessage(err))
		return
	}
	if err := s.validateTargets(c.Request.Context(), req.Targets); err != nil {
		rest.Error(c, rest.ErrBadRequest.Wrap(err, "Log search targets could not be validated"))
		return
	}
	stats := model.NewRequestTargetStatisticsFromArray(&req.Targets)
	taskGroup := TaskGroupModel{
		SearchRequest: &req.Request,
		State:         TaskGroupStateRunning,
		TargetStats:   stats,
	}
	if err := s.db.Create(&taskGroup).Error; err != nil {
		rest.Error(c, err)
		return
	}
	tasks := make([]*TaskModel, 0, len(req.Targets))
	for _, t := range req.Targets {
		target := t
		task := &TaskModel{
			TaskGroupID: taskGroup.ID,
			Target:      &target,
			State:       TaskStateRunning,
		}
		if err := s.db.Create(task).Error; err != nil {
			taskGroup.Delete(s.db, s.logStoreDirectory)
			rest.Error(c, err)
			return
		}
		tasks = append(tasks, task)
	}
	if !s.scheduler.AsyncStart(&taskGroup, tasks) {
		log.Error("Failed to start task group", zap.Uint("task_group_id", taskGroup.ID))
	}
	resp := TaskGroupResponse{
		TaskGroup: taskGroup,
		Tasks:     tasks,
	}
	c.JSON(http.StatusOK, resp)
}

// @Summary List all log search task groups
// @Security JwtAuth
// @Success 200 {array} TaskGroupModel
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/taskgroups [get]
func (s *Service) GetAllTaskGroups(c *gin.Context) {
	var taskGroups []*TaskGroupModel
	err := s.db.Find(&taskGroups).Error
	if err != nil {
		rest.Error(c, err)
		return
	}

	c.JSON(http.StatusOK, taskGroups)
}

// @Summary List tasks in a log search task group
// @Param id path string true "Task Group ID"
// @Security JwtAuth
// @Success 200 {object} TaskGroupResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/taskgroups/{id} [get]
func (s *Service) GetTaskGroup(c *gin.Context) {
	taskGroupID := c.Param("id")
	var taskGroup TaskGroupModel
	var tasks []*TaskModel
	err := s.db.First(&taskGroup, "id = ?", taskGroupID).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	err = s.db.Where("task_group_id = ?", taskGroupID).Find(&tasks).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	resp := TaskGroupResponse{
		TaskGroup: taskGroup,
		Tasks:     tasks,
	}
	c.JSON(http.StatusOK, resp)
}

// @Summary Preview a log search task group
// @Param id path string true "task group id"
// @Security JwtAuth
// @Success 200 {array} PreviewModel
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/taskgroups/{id}/preview [get]
func (s *Service) GetTaskGroupPreview(c *gin.Context) {
	taskGroupID := c.Param("id")
	var lines []PreviewModel
	err := s.db.
		Where("task_group_id = ?", taskGroupID).
		Order("time").
		Limit(TaskMaxPreviewLines).
		Find(&lines).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	c.JSON(http.StatusOK, lines)
}

// @Summary Retry failed tasks in a log search task group
// @Param id path string true "task group id"
// @Security JwtAuth
// @Success 200 {object} rest.EmptyResponse
// @Failure 400 {object} rest.ErrorResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/taskgroups/{id}/retry [post]
func (s *Service) RetryTask(c *gin.Context) {
	taskGroupID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}

	// A second retry could fail and restore Finished/Error while the first
	// request is validating its snapshot. Reject it instead of queuing it.
	if _, busy := s.scheduler.retryingTaskGroups.LoadOrStore(taskGroupID, struct{}{}); busy {
		rest.Error(c, rest.ErrBadRequest.New("Retry already in progress"))
		return
	}
	defer s.scheduler.retryingTaskGroups.Delete(taskGroupID)

	// Currently we can only retry finished task group.
	taskGroup := TaskGroupModel{}
	if err := s.db.Where("id = ? AND state = ?", taskGroupID, TaskGroupStateFinished).First(&taskGroup).Error; err != nil {
		rest.Error(c, err)
		return
	}

	tasks := make([]*TaskModel, 0)
	if err := s.db.Where("task_group_id = ? AND state = ?", taskGroupID, TaskStateError).Find(&tasks).Error; err != nil {
		rest.Error(c, err)
		return
	}

	if len(tasks) == 0 {
		// No tasks to retry
		c.JSON(http.StatusOK, rest.EmptyResponse{})
		return
	}

	targets := make([]model.RequestTargetNode, 0, len(tasks))
	for _, task := range tasks {
		if task.Target == nil {
			rest.Error(c, rest.ErrBadRequest.New("Log search task has no target"))
			return
		}
		targets = append(targets, *task.Target)
	}
	if err := s.validateTargets(c.Request.Context(), targets); err != nil {
		rest.Error(c, rest.ErrBadRequest.Wrap(err, "Log search targets could not be validated"))
		return
	}

	// SyncRun saves Finished before the scheduler releases its slot.
	group := s.scheduler.tryReserve(&taskGroup)
	if group == nil {
		rest.Error(c, rest.ErrBadRequest.New("Task group is still finishing; refresh and retry"))
		return
	}
	err = s.db.WithContext(c.Request.Context()).Transaction(func(transaction *gorm.DB) error {
		result := transaction.Model(&TaskGroupModel{}).
			Where("id = ? AND state = ?", taskGroup.ID, TaskGroupStateFinished).
			Update("state", TaskGroupStateRunning)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return rest.ErrBadRequest.New("Task group changed while validating retry; refresh and retry")
		}
		for _, task := range tasks {
			result = transaction.Model(&TaskModel{}).
				Where("id = ? AND task_group_id = ? AND state = ?", task.ID, taskGroup.ID, TaskStateError).
				Updates(map[string]interface{}{"state": TaskStateRunning, "error": nil})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return rest.ErrBadRequest.New("Task changed while validating retry; refresh and retry")
			}
		}
		return nil
	})
	if err != nil {
		s.scheduler.runningTaskGroups.Delete(taskGroup.ID)
		rest.Error(c, err)
		return
	}
	taskGroup.State = TaskGroupStateRunning
	for _, task := range tasks {
		task.Error = nil
		task.State = TaskStateRunning
	}

	s.scheduler.startReserved(group, tasks)
	c.JSON(http.StatusOK, rest.EmptyResponse{})
}

func (s *Service) validateTargets(ctx context.Context, targets []model.RequestTargetNode) error {
	return utils.ValidateDiagnosticTargets(ctx, targets, func(ctx context.Context, kind model.NodeKind) (map[utils.DiagnosticEndpoint]struct{}, error) {
		return utils.FetchDiagnosticTopology(ctx, s.pdClient, s.etcdClient, kind, false)
	}, log.L())
}

// @Summary Cancel running tasks in a log search task group
// @Param id path string true "task group id"
// @Security JwtAuth
// @Success 200 {object} rest.EmptyResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 400 {object} rest.ErrorResponse
// @Router /logs/taskgroups/{id}/cancel [post]
func (s *Service) CancelTask(c *gin.Context) {
	taskGroupID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}
	taskGroup := TaskGroupModel{}
	err = s.db.First(&taskGroup, taskGroupID).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	if taskGroup.State != TaskGroupStateRunning {
		rest.Error(c, rest.ErrBadRequest.New("Task is not running"))
		return
	}
	s.scheduler.AsyncAbort(uint(taskGroupID))
	c.JSON(http.StatusOK, rest.EmptyResponse{})
}

// @Summary Delete a log search task group
// @Param id path string true "task group id"
// @Security JwtAuth
// @Success 200 {object} rest.EmptyResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/taskgroups/{id} [delete]
func (s *Service) DeleteTaskGroup(c *gin.Context) {
	taskGroupID := c.Param("id")
	taskGroup := TaskGroupModel{}
	err := s.db.Where("id = ? AND state != ?", taskGroupID, TaskGroupStateRunning).First(&taskGroup).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	err = s.db.WithContext(c.Request.Context()).Transaction(func(transaction *gorm.DB) error {
		result := transaction.Where("id = ? AND state != ?", taskGroup.ID, TaskGroupStateRunning).Delete(&TaskGroupModel{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return rest.ErrBadRequest.New("Task group changed before deletion; refresh and retry")
		}
		if err := transaction.Where("task_group_id = ?", taskGroup.ID).Delete(&PreviewModel{}).Error; err != nil {
			return err
		}
		return transaction.Where("task_group_id = ?", taskGroup.ID).Delete(&TaskModel{}).Error
	})
	if err != nil {
		rest.Error(c, err)
		return
	}
	removeTaskGroupDirectory(s.logStoreDirectory, taskGroup.ID, taskGroup.LogStoreDir)
	c.JSON(http.StatusOK, rest.EmptyResponse{})
}

// @Summary Generate a download token for downloading logs
// @Produce plain
// @Param id query []string false "task id" collectionFormat(csv)
// @Security JwtAuth
// @Success 200 {string} string "xxx"
// @Failure 400 {object} rest.ErrorResponse
// @Failure 401 {object} rest.ErrorResponse
// @Router /logs/download/acquire_token [get]
func (s *Service) GetDownloadToken(c *gin.Context) {
	ids := c.QueryArray("id")
	if err := s.validateDownloadTaskIDs(ids); err != nil {
		rest.Error(c, err)
		return
	}
	str := strings.Join(ids, ",")
	token, err := utils.NewJWTStringWithExpire("logs/download", str, downloadTokenTTL)
	if err != nil {
		rest.Error(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.String(http.StatusOK, token)
}

func (s *Service) validateDownloadTaskIDs(ids []string) error {
	if len(ids) == 0 {
		return rest.ErrBadRequest.New("Expect at least 1 target")
	}

	for _, id := range ids {
		parsedID, err := strconv.ParseUint(id, 10, 64)
		if err != nil || parsedID == 0 {
			return rest.ErrBadRequest.New("Invalid task ID")
		}

		var task TaskModel
		err = s.db.
			Where("id = ? AND state = ?", parsedID, TaskStateFinished).
			First(&task).
			Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return rest.ErrBadRequest.New("Task is not ready for download")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// @Summary Download logs
// @Produce application/x-tar,application/zip
// @Param token query string true "download token"
// @Failure 400 {object} rest.ErrorResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
// @Router /logs/download [get]
func (s *Service) DownloadLogs(c *gin.Context) {
	token := c.Query("token")
	str, err := utils.ParseJWTString("logs/download", token)
	if err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}
	ids := strings.Split(str, ",")
	tasks := make([]taskDownload, 0, len(ids))
	for _, id := range ids {
		var task TaskModel
		if s.db.
			Where("id = ? AND state = ?", id, TaskStateFinished).
			First(&task).
			Error == nil {
			var taskGroup TaskGroupModel
			if s.db.First(&taskGroup, task.TaskGroupID).Error != nil {
				continue
			}
			logPath, err := resolveTaskLogPath(&task, s.logStoreDirectory, taskGroup.LogStoreDir)
			if err != nil {
				log.Warn("Ignore log download with invalid path", zap.Uint("task_id", task.ID), zap.Error(err))
				continue
			}
			tasks = append(tasks, taskDownload{task: &task, path: logPath})
			// Ignore errors silently
		}
	}

	switch len(tasks) {
	case 0:
		rest.Error(c, rest.ErrBadRequest.New("Expect at least 1 target"))
	case 1:
		serveTaskForDownload(tasks[0], c)
	default:
		serveMultipleTaskForDownload(tasks, c)
	}
}

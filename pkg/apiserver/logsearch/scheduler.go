// Copyright 2024 PingCAP, Inc. Licensed under Apache-2.0.

package logsearch

import (
	"sync"

	"github.com/pingcap/log"
	"go.uber.org/zap"
)

const (
	TaskMaxPreviewLines      = 500
	TaskGroupMaxPreviewLines = 5000
)

type Scheduler struct {
	runningTaskGroups  sync.Map
	retryingTaskGroups sync.Map // Group IDs held from the first read through retry dispatch.
	service            *Service
}

func NewScheduler(service *Service) *Scheduler {
	return &Scheduler{service: service}
}

func (s *Scheduler) AsyncStart(taskGroupModel *TaskGroupModel, tasksModel []*TaskModel) bool {
	group := s.tryReserve(taskGroupModel)
	if group == nil {
		return false
	}
	s.startReserved(group, tasksModel)
	return true
}

// tryReserve claims the group before a retry changes its persisted state.
func (s *Scheduler) tryReserve(model *TaskGroupModel) *TaskGroup {
	group := &TaskGroup{service: s.service, model: model}
	if _, busy := s.runningTaskGroups.LoadOrStore(model.ID, group); busy {
		return nil
	}
	return group
}

func (s *Scheduler) startReserved(taskGroup *TaskGroup, tasksModel []*TaskModel) {
	log.Debug("Scheduler start task group", zap.Uint("task_group_id", taskGroup.model.ID))

	previewsLinesPerTask := TaskGroupMaxPreviewLines / len(tasksModel)
	if previewsLinesPerTask > TaskMaxPreviewLines {
		previewsLinesPerTask = TaskMaxPreviewLines
	}

	taskGroup.maxPreviewLinesPerTask = previewsLinesPerTask
	taskGroup.InitTasks(s.service.lifecycleCtx, tasksModel)

	go func() {
		taskGroup.SyncRun()
		s.runningTaskGroups.Delete(taskGroup.model.ID)

		log.Debug("Scheduler task group finished", zap.Uint("task_group_id", taskGroup.model.ID))
	}()
}

func (s *Scheduler) AsyncAbort(taskGroupID uint) bool {
	log.Debug("Scheduler abort task group", zap.Uint("task_group_id", taskGroupID))

	v, ok := s.runningTaskGroups.Load(taskGroupID)
	if !ok {
		log.Warn("Scheduler abort task group failed, task group is not running", zap.Uint("task_group_id", taskGroupID))
		return false
	}
	taskGroup := v.(*TaskGroup)
	taskGroup.AbortAll()
	return true
}

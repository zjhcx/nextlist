package meilisearch

import (
	"context"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/search/searcher"
	log "github.com/sirupsen/logrus"
)

// QueuedTask represents a task in the queue
type QueuedTask struct {
	Parent    string
	Objs      []model.Obj // current file system state
	Depth     int         // path depth for sorting
	EnqueueAt time.Time   // enqueue time
}

// TaskQueueManager manages the task queue for async index operations
type TaskQueueManager struct {
	queue        map[string]*QueuedTask // parent -> task
	pendingTasks map[string][]int64     // parent -> all submitted taskUIDs
	mu           sync.RWMutex
	wakeCh       chan struct{}
	stopCh       chan struct{}
	m            *Meilisearch
	consuming    atomic.Bool // flag to prevent concurrent consumption
}

// NewTaskQueueManager creates a new task queue manager
func NewTaskQueueManager(m *Meilisearch) *TaskQueueManager {
	return &TaskQueueManager{
		wakeCh: make(chan struct{}, 1),
		stopCh: make(chan struct{}),
		m:      m,
	}
}

// calculateDepth calculates the depth of a path
func calculateDepth(path string) int {
	if path == "/" {
		return 0
	}
	return strings.Count(strings.Trim(path, "/"), "/") + 1
}

// Enqueue enqueues a task with current file system state
func (tqm *TaskQueueManager) Enqueue(parent string, objs []model.Obj) {
	tqm.mu.Lock()
	if tqm.queue == nil {
		tqm.queue = make(map[string]*QueuedTask)
	}
	// deduplicate: overwrite existing task with the same parent
	tqm.queue[parent] = &QueuedTask{
		Parent:    parent,
		Objs:      objs,
		Depth:     calculateDepth(parent),
		EnqueueAt: time.Now(),
	}
	tqm.mu.Unlock()

	select {
	case tqm.wakeCh <- struct{}{}:
	default:
	}
	log.Debugf("enqueued update task for parent: %s, depth: %d, objs: %d", parent, calculateDepth(parent), len(objs))
}

// Start starts the task queue consumer; parks with zero wakeups while idle.
func (tqm *TaskQueueManager) Start() {
	go func() {
		var timer *time.Timer
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()
		for {
			select {
			case <-tqm.wakeCh:
			case <-tqm.stopCh:
				log.Info("task queue manager stopped")
				return
			}

			for {
				if timer == nil {
					timer = time.NewTimer(30 * time.Second)
				} else {
					timer.Reset(30 * time.Second)
				}
				select {
				case <-timer.C:
					tqm.consume()
					tqm.mu.RLock()
					hasMore := len(tqm.queue) > 0
					tqm.mu.RUnlock()
					if !hasMore {
						break
					}
					continue
				case <-tqm.stopCh:
					log.Info("task queue manager stopped")
					return
				}
				break
			}
		}
	}()
	log.Info("task queue manager started (demand-driven, 30s batch window)")
}

// Stop stops the task queue consumer
func (tqm *TaskQueueManager) Stop() {
	close(tqm.stopCh)
}

// consume processes all tasks in the queue
func (tqm *TaskQueueManager) consume() {
	// Prevent concurrent consumption
	if !tqm.consuming.CompareAndSwap(false, true) {
		log.Warn("previous consume still running, skip this round")
		return
	}
	defer tqm.consuming.Store(false)

	tqm.mu.Lock()
	if len(tqm.queue) == 0 {
		tqm.queue = nil
		tqm.mu.Unlock()
		return
	}
	// extract all tasks
	tasks := make([]*QueuedTask, 0, len(tqm.queue))
	for _, task := range tqm.queue {
		tasks = append(tasks, task)
	}
	// clear queue so idle periods retain zero map buckets
	tqm.queue = nil
	tqm.mu.Unlock()

	log.Infof("consuming task queue: %d tasks", len(tasks))

	// sort tasks: shallow paths first, then by enqueue time
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].Depth != tasks[j].Depth {
			return tasks[i].Depth < tasks[j].Depth
		}
		return tasks[i].EnqueueAt.Before(tasks[j].EnqueueAt)
	})

	ctx := context.Background()

	// execute tasks in order
	for _, task := range tasks {
		// Check if there are pending tasks for this parent
		tqm.mu.RLock()
		pendingTaskUIDs, hasPending := tqm.pendingTasks[task.Parent]
		tqm.mu.RUnlock()

		if hasPending && len(pendingTaskUIDs) > 0 {
			// Check all pending task statuses
			allCompleted := true
			for _, taskUID := range pendingTaskUIDs {
				taskStatus, err := tqm.m.getTaskStatus(ctx, taskUID)
				if err != nil {
					log.Errorf("failed to get task status for parent %s (taskUID: %d): %v", task.Parent, taskUID, err)
					// If we can't get status, assume it's done and continue checking
					continue
				}

				// Check if task is still running
				if taskStatus == "enqueued" || taskStatus == "processing" {
					log.Warnf("skipping task for parent %s: previous task %d still %s", task.Parent, taskUID, taskStatus)
					allCompleted = false
					break // No need to check remaining tasks
				}
			}

			if !allCompleted {
				// Re-enqueue the task if not already in queue (avoid overwriting newer snapshots)
				tqm.mu.Lock()
				if tqm.queue == nil {
					tqm.queue = make(map[string]*QueuedTask)
				}
				if _, exists := tqm.queue[task.Parent]; !exists {
					tqm.queue[task.Parent] = task
					log.Debugf("re-enqueued skipped task for parent %s due to pending tasks", task.Parent)
				} else {
					log.Debugf("skipped task for parent %s not re-enqueued (newer task already in queue)", task.Parent)
				}
				tqm.mu.Unlock()
				continue // Skip this task, some previous tasks are still running
			}

			// All tasks are in terminal state, remove from pending
			log.Debugf("all previous tasks for parent %s are completed, proceeding with new task", task.Parent)
			tqm.mu.Lock()
			delete(tqm.pendingTasks, task.Parent)
			if len(tqm.pendingTasks) == 0 {
				tqm.pendingTasks = nil
			}
			tqm.mu.Unlock()
		}

		// Execute the task
		tqm.executeTask(ctx, task)
	}

	log.Infof("task queue consumption completed")
}

// executeTask executes a single task
func (tqm *TaskQueueManager) executeTask(ctx context.Context, task *QueuedTask) {
	parent := task.Parent
	currentObjs := task.Objs

	// Query index to get old state
	nodes, err := tqm.m.Get(ctx, parent)
	if err != nil {
		log.Errorf("failed to get indexed nodes for parent %s: %v", parent, err)
		return
	}

	names := make([]string, len(nodes))
	for i := range nodes {
		names[i] = nodes[i].Name
	}
	removed, added := searcher.DiffNames(names, currentObjs)
	var pathsToDelete []string
	for _, name := range removed {
		child := path.Join(parent, name)
		if !op.HasStorage(child) {
			pathsToDelete = append(pathsToDelete, child)
		}
	}

	var allTaskUIDs []int64

	// Execute delete first
	if len(pathsToDelete) > 0 {
		log.Debugf("executing delete for parent %s: %d paths", parent, len(pathsToDelete))
		taskUIDs, err := tqm.m.batchDeleteWithTaskUID(ctx, pathsToDelete)
		if err != nil {
			log.Errorf("failed to batch delete for parent %s: %v", parent, err)
			// Continue to add even if delete fails
		} else {
			allTaskUIDs = append(allTaskUIDs, taskUIDs...)
		}
	}

	// Collect objects to add
	nodesToAdd := make([]model.SearchNode, len(added))
	for i, obj := range added {
		nodesToAdd[i] = model.SearchNode{Parent: parent, Name: obj.GetName(), IsDir: obj.IsDir(), Size: obj.GetSize()}
	}

	// Execute add
	if len(nodesToAdd) > 0 {
		log.Debugf("executing add for parent %s: %d nodes", parent, len(nodesToAdd))
		taskUIDs, err := tqm.m.batchIndexWithTaskUID(ctx, nodesToAdd)
		if err != nil {
			log.Errorf("failed to batch index for parent %s: %v", parent, err)
		} else {
			allTaskUIDs = append(allTaskUIDs, taskUIDs...)
		}
	}

	// Record all task UIDs for this parent
	if len(allTaskUIDs) > 0 {
		tqm.mu.Lock()
		if tqm.pendingTasks == nil {
			tqm.pendingTasks = make(map[string][]int64)
		}
		tqm.pendingTasks[parent] = allTaskUIDs
		tqm.mu.Unlock()
		log.Debugf("recorded %d taskUIDs for parent %s", len(allTaskUIDs), parent)
	}
}

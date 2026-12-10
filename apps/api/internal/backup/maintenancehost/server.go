package maintenancehost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type record struct {
	Request          Request `json:"request"`
	Status           Status  `json:"status"`
	InterruptedPhase string  `json:"interruptedPhase,omitempty"`
}
type peerKey struct{}
type service struct {
	cfg       Config
	execute   Executor
	mu        sync.Mutex
	enqueueMu sync.Mutex
	updateMu  sync.Mutex
	writeMu   sync.Mutex
	records   map[string]record
	active    bool
	poisoned  bool
	wake      chan Request
	handlers  sync.WaitGroup
	closing   bool
}

// Serve is Linux/root-only. The socket directory is deployment-owned; access
// to its world-connectable socket is restricted by kernel peer credentials.
// Root config and state are never writable by the API UID.
func Serve(ctx context.Context, cfg Config, executor Executor) error {
	if !rootHost() || executor == nil {
		return ErrUnavailable
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return ErrUnavailable
	}
	cfg, err = DecodeConfig(strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(cfg.StateDir, "host.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	defer lock.Close()
	if !trustedPath(lock.Name(), false, true) {
		return ErrConflict
	}
	if err := lockFile(lock); err != nil {
		return err
	}
	defer unlockFile(lock)
	s := &service{cfg: cfg, execute: executor, records: map[string]record{}, wake: make(chan Request, 1)}
	if s.load() != nil {
		return ErrUnavailable
	}
	if info, err := os.Lstat(cfg.Socket); err == nil {
		// Only a stale socket owned by root may be removed after the daemon lock.
		if info.Mode()&os.ModeSocket == 0 || !socketOwned(info) {
			return ErrUnavailable
		}
		if conn, e := net.DialTimeout("unix", cfg.Socket, time.Second); e == nil {
			conn.Close()
			return ErrConflict
		}
		if os.Remove(cfg.Socket) != nil {
			return ErrUnavailable
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ErrUnavailable
	}
	listener, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return ErrUnavailable
	}
	defer listener.Close()
	if os.Chmod(cfg.Socket, 0o666) != nil {
		return ErrUnavailable
	}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		uid, _ := peerUID(c)
		return context.WithValue(ctx, peerKey{}, uid)
	}}
	workerContext, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); s.worker(workerContext) }()
	go func() { <-workerContext.Done(); _ = server.Close() }()
	err = server.Serve(listener)
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	_ = server.Close()
	s.handlers.Wait()
	stopWorker()
	// Keep the host lock until all copy/import/service callbacks have returned.
	// A restarted daemon must not race an old executor's final durable status.
	<-workerDone
	if err == http.ErrServerClosed || ctx.Err() != nil {
		return nil
	}
	return ErrUnavailable
}

func (s *service) load() error {
	dir, err := os.Open(s.cfg.StateDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	removed := false
	var stale []string
	entries := 0
	for {
		batch, readErr := dir.ReadDir(64)
		for _, entry := range batch {
			// 崩溃只会在 persist 的临时文件阶段留下 .host-record-*。启动时先清理，
			// 否则这些残留既永久占用目录，也会被计入启动容量而拒绝启动。
			if strings.HasPrefix(entry.Name(), ".host-record-") {
				if entry.Type().IsRegular() {
					stale = append(stale, filepath.Join(s.cfg.StateDir, entry.Name()))
				}
				continue
			}
			entries++
			if entries > 257 {
				return ErrUnavailable
			}
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(entry.Name(), ".json")
			if !hexID.MatchString(id) {
				return ErrUnavailable
			}
			data, err := readTrusted(filepath.Join(s.cfg.StateDir, entry.Name()), 64<<10)
			if err != nil {
				return err
			}
			var r record
			if decode(strings.NewReader(string(data)), &r, 64<<10) != nil || !validRecord(r) || r.Request.ID != id {
				return ErrUnavailable
			}
			s.records[id] = r
			if r.Status.State == "queued" || r.Status.State == "preparing" || r.Status.State == "maintaining" {
				r.InterruptedPhase = r.Status.Phase
				r.Status.State, r.Status.Phase, r.Status.ErrorCode = "needsRecovery", "interrupted", "interrupted"
				r.Status.UpdatedAt = time.Now().UTC()
				if s.persist(r) != nil {
					return ErrUnavailable
				}
				s.records[id] = r
			}
			// needsRecovery 不再把宿主永久锁死：清 active 的唯一路径是 worker 的最终
			// update，而它只为新入队请求运行，入队又在 active 为真时直接 409 —— 一次
			// 维护被中断后（且重启后同一段代码又设回 true）就再也发不出任何请求，
			// 只能手工改状态文件。恢复判定留给执行器的 preflight：状态仍不完整时它会
			// 以 maintenance_failed 失败，可见且可重试。
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return ErrUnavailable
		}
	}
	// 目录读取期间删除条目可能跳过后续项，因此遍历结束后再清理崩溃残留。
	for _, name := range stale {
		if os.Remove(name) == nil {
			removed = true
		}
	}
	if removed && syncDir(s.cfg.StateDir) != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *service) persist(r record) error {
	// 串行化临时文件的创建、改名与清理；调用方可能来自入队或 worker。
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if !validRecord(r) {
		return ErrUnavailable
	}
	data, err := json.Marshal(r)
	if err != nil {
		return ErrUnavailable
	}
	file, err := os.CreateTemp(s.cfg.StateDir, ".host-record-")
	if err != nil {
		return ErrUnavailable
	}
	name := file.Name()
	defer os.Remove(name)
	defer file.Close()
	if _, err = file.Write(append(data, '\n')); err != nil || file.Sync() != nil || file.Close() != nil {
		return ErrUnavailable
	}
	// This is a helper-owned status record, not an arbitrary publication target.
	if os.Rename(name, filepath.Join(s.cfg.StateDir, r.Request.ID+".json")) != nil || syncDir(s.cfg.StateDir) != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		http.Error(w, "unavailable", 503)
		return
	}
	s.handlers.Add(1)
	s.mu.Unlock()
	defer s.handlers.Done()
	w.Header().Set("Cache-Control", "no-store")
	uid, ok := r.Context().Value(peerKey{}).(int)
	if !ok || uid != s.cfg.APIUID {
		http.Error(w, "unavailable", http.StatusForbidden)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "unavailable", 400)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/v1/plans" {
		items := []Plan{}
		for _, p := range s.cfg.Plans {
			cfg, err := LoadTemplate(p)
			if err != nil {
				continue
			}
			items = append(items, Plan{p.ID, p.Template.SHA256, cfg.Driver, cfg.Preservation != nil && cfg.Preservation.QuarantineQueues})
		}
		hostJSON(w, 200, struct {
			Items []Plan `json:"items"`
		}{items})
		return
	}
	if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/requests/") {
		id := strings.TrimPrefix(r.URL.Path, "/v1/requests/")
		s.mu.Lock()
		record, ok := s.records[id]
		s.mu.Unlock()
		if !hexID.MatchString(id) || !ok {
			http.Error(w, "not found", 404)
			return
		}
		hostJSON(w, 200, record.Status)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/v1/requests" {
		http.Error(w, "not found", 404)
		return
	}
	var req Request
	if decode(r.Body, &req, 8192) != nil || !ValidRequest(req) {
		http.Error(w, "unavailable", 400)
		return
	}
	var plan *ApprovedPlan
	for _, candidate := range s.cfg.Plans {
		if candidate.ID == req.PlanID && candidate.Template.SHA256 == req.TemplateSHA256 {
			v := candidate
			plan = &v
			break
		}
	}
	if plan == nil {
		http.Error(w, "conflict", 409)
		return
	}
	if _, err := LoadTemplate(*plan); err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	// 检查与落盘由 enqueueMu 串行化；s.mu 只在读写内存映射时短暂持有，
	// 避免 persist 的多次 fsync 阻塞 GET 状态轮询。active 为假时没有 worker
	// 在处理请求，因此不需要用 s.mu 覆盖整个检查-落盘过程。
	s.enqueueMu.Lock()
	defer s.enqueueMu.Unlock()
	s.mu.Lock()
	existing, ok := s.records[req.ID]
	active, poisoned := s.active, s.poisoned
	s.mu.Unlock()
	if ok {
		if existing.Request != req {
			http.Error(w, "conflict", 409)
		} else {
			hostJSON(w, 202, existing.Status)
		}
		return
	}
	if poisoned {
		http.Error(w, "unavailable", 503)
		return
	}
	if active {
		http.Error(w, "conflict", 409)
		return
	}
	// 失败或已中断的记录允许同一 WebJob 以新 nonce 重试；终态记录由
	// evictTerminal 回收，避免记录只增不减把入队永久卡在上限。
	s.mu.Lock()
	for _, existing := range s.records {
		if existing.Status.State == "failed" || existing.Status.State == "needsRecovery" {
			continue
		}
		if existing.Request.PlanID == req.PlanID && existing.Request.WebJob == req.WebJob {
			s.mu.Unlock()
			http.Error(w, "conflict", 409)
			return
		}
	}
	count := len(s.records)
	s.mu.Unlock()
	for count >= 128 {
		evicted, err := s.evictTerminal()
		if err != nil {
			s.mu.Lock()
			s.poisoned = true
			s.mu.Unlock()
			http.Error(w, "unavailable", 503)
			return
		}
		if !evicted {
			http.Error(w, "conflict", 409)
			return
		}
		s.mu.Lock()
		count = len(s.records)
		s.mu.Unlock()
	}
	now := time.Now().UTC()
	rec := record{Request: req, Status: Status{Version: 1, ID: req.ID, PlanID: req.PlanID, WebJob: req.WebJob, State: "queued", Phase: "queued", CreatedAt: now, UpdatedAt: now}}
	if s.persist(rec) != nil {
		s.mu.Lock()
		s.poisoned = true
		s.mu.Unlock()
		http.Error(w, "unavailable", 503)
		return
	}
	s.mu.Lock()
	s.records[req.ID] = rec
	s.active = true
	s.mu.Unlock()
	s.wake <- req
	hostJSON(w, 202, rec.Status)
}

// evictTerminal 回收最旧的一条 failed/succeeded 记录，为新的维护请求腾出容量。
// needsRecovery 是 Resolve 的恢复依据，不回收；优先回收 failed，尽量保留成功记录用于重放防护。
// 调用方持有 enqueueMu；s.mu 只用于挑选和删除内存条目，避免目录 fsync 阻塞状态轮询。
func (s *service) evictTerminal() (bool, error) {
	s.mu.Lock()
	victim := ""
	victimFailed := false
	var victimAt time.Time
	for id, r := range s.records {
		state := r.Status.State
		if state != "failed" && state != "succeeded" {
			continue
		}
		failed := state == "failed"
		at := r.Status.UpdatedAt
		if victim == "" || (failed && !victimFailed) || (failed == victimFailed && (at.Before(victimAt) || (at.Equal(victimAt) && id < victim))) {
			victim, victimFailed, victimAt = id, failed, at
		}
	}
	s.mu.Unlock()
	if victim == "" {
		return false, nil
	}
	name := filepath.Join(s.cfg.StateDir, victim+".json")
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		// #54：删除失败是持久化故障，不能与「无可淘汰项」混为 (false,nil)。
		return false, ErrUnavailable
	}
	// unlink 已成功后磁盘记录不复存在；即使目录 fsync 失败也必须同步删除内存
	// 条目，否则重启后记录静默消失。fsync 失败属于持久化故障，交由调用方停用宿主。
	syncErr := syncDir(s.cfg.StateDir)
	s.mu.Lock()
	delete(s.records, victim)
	s.mu.Unlock()
	if syncErr != nil {
		return false, ErrUnavailable
	}
	return true, nil
}

func hostJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *service) update(id, state, phase, code string) error {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	s.mu.Lock()
	rec, ok := s.records[id]
	if !ok {
		// worker 只更新已入队的记录；记录缺失说明内存状态已损坏，停用宿主
		// 以便入队返回 unavailable，而不是伪装成可重试的 409 conflict。
		s.poisoned = true
		s.mu.Unlock()
		return ErrUnavailable
	}
	if s.poisoned {
		s.mu.Unlock()
		return ErrUnavailable
	}
	rec.Status.State, rec.Status.Phase, rec.Status.ErrorCode = state, phase, code
	rec.Status.UpdatedAt = time.Now().UTC()
	step := phase
	switch phase {
	case "preparing":
		step = "checking-source"
	case "maintenance":
		step = "preflight"
	}
	if phase == "completed" && state != "succeeded" && rec.Status.Progress != nil {
		step = rec.Status.Progress.Step
	}
	if rec.Status.Progress == nil || rec.Status.Progress.Step != step {
		rec.Status.Progress = &Progress{Step: step, StartedAt: rec.Status.UpdatedAt}
	}
	s.mu.Unlock()
	// 持久化包含多次 fsync；放到锁外，避免阶段切换期间 GET 与入队被磁盘 IO
	// 阻塞。updateMu 保证同一记录的阶段更新不会被并发观察覆盖。
	if s.persist(rec) != nil {
		s.mu.Lock()
		s.poisoned = true
		s.mu.Unlock()
		return ErrUnavailable
	}
	s.mu.Lock()
	s.records[id] = rec
	s.mu.Unlock()
	return nil
}

func (s *service) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-s.wake:
			s.process(ctx, req)
		}
	}
}

func (s *service) process(ctx context.Context, req Request) {
	// net/http 只恢复 handler 内的 panic；Executor/phase 回调运行在本 goroutine，
	// 必须自行兜底，否则整个维护守护进程退出并漏掉最终状态落盘。
	defer func() {
		if recover() == nil {
			return
		}
		_ = s.update(req.ID, "needsRecovery", "completed", "interrupted")
		s.mu.Lock()
		s.active = false
		s.mu.Unlock()
	}()
	var plan ApprovedPlan
	for _, p := range s.cfg.Plans {
		if p.ID == req.PlanID {
			plan = p
			break
		}
	}
	if s.update(req.ID, "preparing", "preparing", "") != nil {
		// 初次阶段切换失败不能把记录永久留在 queued 并保持 active：尽力写入
		// needsRecovery，让执行器的 preflight 决定恢复；落盘失败会由 update
		// 标记 poisoned，入队改为 unavailable。
		_ = s.update(req.ID, "needsRecovery", "completed", "interrupted")
		s.mu.Lock()
		s.active = false
		s.mu.Unlock()
		return
	}
	phase := func(value string) error {
		switch value {
		case "preparing", "importing":
			return s.update(req.ID, "preparing", value, "")
		case "maintenance":
			return s.update(req.ID, "maintaining", value, "")
		case "checking-source", "copying", "checking-copy":
			return s.progress(req.ID, "preparing", "preparing", value)
		case "preflight", "stopping", "installing", "validating", "committing", "starting", "health-check", "rolling-back", "recovering-original":
			return s.progress(req.ID, "maintaining", "maintenance", value)
		default:
			return ErrUnavailable
		}
	}
	outcome, err := s.execute(ctx, req, plan, phase)
	if outcome.State != "succeeded" && outcome.State != "failed" && outcome.State != "needsRecovery" {
		outcome = Outcome{"needsRecovery", "interrupted"}
	}
	if err != nil && outcome.State == "succeeded" {
		outcome = Outcome{"needsRecovery", "interrupted"}
	}
	if outcome.ErrorCode != "" && outcome.ErrorCode != "source_unavailable" && outcome.ErrorCode != "preparation_failed" && outcome.ErrorCode != "import_failed" && outcome.ErrorCode != "maintenance_failed" && outcome.ErrorCode != "interrupted" {
		outcome.ErrorCode = "unavailable"
	}
	if s.update(req.ID, outcome.State, "completed", outcome.ErrorCode) != nil {
		return
	}
	s.mu.Lock()
	// needsRecovery 可见且可通过 preflight 重试；永久保持 active 会让宿主编排
	// 在重启前拒绝所有新请求，与 load() 的恢复约定矛盾。
	s.active = false
	s.mu.Unlock()
}

func (s *service) progress(id, state, phase, step string) error {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok || s.poisoned {
		return ErrUnavailable
	}
	rec.Status.State, rec.Status.Phase = state, phase
	rec.Status.UpdatedAt = time.Now().UTC()
	if rec.Status.Progress == nil || rec.Status.Progress.Step != step {
		rec.Status.Progress = &Progress{Step: step, StartedAt: rec.Status.UpdatedAt}
	}
	// Stage observations remain in memory. Only the existing coarse state
	// transitions persist records; progress cannot add transaction IO or alter
	// the outcome of a service-control or data-switch operation.
	s.records[id] = rec
	return nil
}

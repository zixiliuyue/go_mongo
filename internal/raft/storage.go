// Package raft 的持久状态存储层。
//
// Raft 的安全性依赖三项状态在节点崩溃重启后不丢失（Raft 论文 Figure 2 "Persistent state"）：
//   - currentTerm：已知最新任期。若丢失，节点可能以更低任期参与，破坏任期单调性；
//   - votedFor：当前任期投票对象。若丢失，节点重启后可能在同一任期内二次投票，
//     从而在一个任期选出两个 leader，破坏“选举安全性”；
//   - log：复制日志。若丢失，已提交的数据可能回滚，破坏“状态机安全性”。
//
// 本文件抽象 Storage 接口，并提供两种实现：
//   - MemoryStorage：内存实现，仅用于测试（重启不保留）；
//   - FileStorage：文件实现，通过“写临时文件 + 原子 rename”保证崩溃时状态文件
//     不被写坏（要么是旧完整版本，要么是新完整版本）。
//
// 每次修改持久状态后，节点都会调用 persist() 落盘，确保任一时刻崩溃都能恢复到
// 一致的持久状态。
package raft

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// 以下包级函数变量是为“错误分支可测性”预留的注入点（seam）。
// 生产环境它们指向真实的标准库实现；测试可临时替换以确定性地触发写盘/编码失败等
// 在正常环境几乎不可复现的错误路径，从而实现对错误处理逻辑的完整覆盖。
var (
	// osMkdirAll 对应 os.MkdirAll（创建目录）。
	osMkdirAll = os.MkdirAll
	// osRename 对应 os.Rename（原子重命名）。
	osRename = os.Rename
	// osReadFile 对应 os.ReadFile（读取整文件）。
	osReadFile = os.ReadFile
	// jsonMarshalState 对应 json.Marshal（序列化状态）。
	jsonMarshalState = json.Marshal
	// openTempFileFn 打开临时文件，返回可写入/同步/关闭的句柄。
	openTempFileFn = defaultOpenTempFile
)

// syncWriteCloser 抽象临时文件句柄所需的最小方法集，便于测试注入失败。
type syncWriteCloser interface {
	Write(p []byte) (int, error)
	Sync() error
	Close() error
}

// defaultOpenTempFile 是 openTempFileFn 的默认实现：以覆盖写方式打开临时文件。
func defaultOpenTempFile(name string) (syncWriteCloser, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
}

// PersistentState 是需要持久化的 Raft 状态快照。
type PersistentState struct {
	CurrentTerm uint64     `json:"current_term"` // 已知最新任期
	VotedFor    string     `json:"voted_for"`    // 当前任期投票对象（""表示未投票）
	Log         []LogEntry `json:"log"`          // 复制日志（含索引 0 哨兵）
}

// Storage 抽象 Raft 持久状态的读写。实现需保证并发安全与崩溃一致性。
type Storage interface {
	// Save 原子地持久化整份状态快照。
	Save(state PersistentState) error
	// Load 读取已持久化的状态；若无历史状态返回 (zero, false, nil)。
	Load() (PersistentState, bool, error)
}

// MemoryStorage 是内存版 Storage，仅用于测试（进程退出后不保留）。
type MemoryStorage struct {
	mu     sync.Mutex
	state  PersistentState
	loaded bool
}

// NewMemoryStorage 创建一个空的内存存储。
func NewMemoryStorage() *MemoryStorage {
	return &MemoryStorage{}
}

// Save 保存状态快照到内存（做一次深拷贝，避免外部切片被后续修改影响）。
func (m *MemoryStorage) Save(state PersistentState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := state
	cp.Log = append([]LogEntry(nil), state.Log...)
	m.state = cp
	m.loaded = true
	return nil
}

// Load 从内存读取状态；从未保存过时返回 loaded=false。
func (m *MemoryStorage) Load() (PersistentState, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.loaded {
		return PersistentState{}, false, nil
	}
	cp := m.state
	cp.Log = append([]LogEntry(nil), m.state.Log...)
	return cp, true, nil
}

// FileStorage 是文件版 Storage，将状态以 JSON 持久化到磁盘。
//
// 采用“写临时文件 + fsync + 原子 rename”策略：即使在写入过程中崩溃，
// 原状态文件也不会被破坏，重启后要么读到旧完整版本、要么读到新完整版本。
type FileStorage struct {
	mu   sync.Mutex
	path string // 状态文件路径
}

// raftStateFileName 是 Raft 持久状态文件的固定名称。
const raftStateFileName = "raft-state.json"

// NewFileStorage 在指定目录创建/打开文件存储。目录不存在时会尝试创建。
func NewFileStorage(dir string) (*FileStorage, error) {
	if err := osMkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &FileStorage{path: filepath.Join(dir, raftStateFileName)}, nil
}

// Save 原子地将状态写入磁盘：先写临时文件并 fsync，再 rename 覆盖正式文件。
func (f *FileStorage) Save(state PersistentState) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	data, err := jsonMarshalState(state)
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	file, err := openTempFileFn(tmp)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	// fsync 确保数据真正落盘后再 rename，避免崩溃丢失。
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	// 原子 rename：POSIX 保证 rename 是原子操作。
	return osRename(tmp, f.path)
}

// Load 从磁盘读取状态；文件不存在时返回 loaded=false（首次启动的正常情况）。
func (f *FileStorage) Load() (PersistentState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	data, err := osReadFile(f.path)
	if os.IsNotExist(err) {
		return PersistentState{}, false, nil
	}
	if err != nil {
		return PersistentState{}, false, err
	}
	var state PersistentState
	if err := json.Unmarshal(data, &state); err != nil {
		return PersistentState{}, false, err
	}
	return state, true, nil
}

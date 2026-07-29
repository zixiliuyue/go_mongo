// Package server 的慢查询分析器（profiler）。
//
// 背景与动机：
//
//	项目已有聚合指标（P50/P90/P99）与单查询 explain，但缺少“定位某条具体慢命令”
//	的手段。本文件实现 MongoDB 风格的数据库分析器：为命令记录执行耗时，超过可配置
//	阈值 slowms 的命令写入内存中的 system.profile 环形缓冲，供 setProfilingLevel /
//	profile 命令控制、以及查询 <db>.system.profile 集合读取。
//
// 分析级别（对齐 MongoDB）：
//   - 0：关闭分析（默认）；
//   - 1：仅记录耗时超过 slowms 的“慢”命令；
//   - 2：记录所有命令。
//
// 设计取舍：profile 记录常驻内存环形缓冲（容量上限固定），不落盘；这满足运维定位
// 慢查询的核心诉求，避免为分析数据引入持久化开销（与项目既有取舍一致）。
package server

import (
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// 分析级别常量。
const (
	profileOff  = 0 // 关闭
	profileSlow = 1 // 仅记录慢命令
	profileAll  = 2 // 记录全部命令
)

// defaultSlowMS 是默认慢命令阈值（毫秒），与 MongoDB 默认值一致。
const defaultSlowMS = 100

// defaultProfileCapacity 是内存 system.profile 环形缓冲容量（保留最近 N 条）。
const defaultProfileCapacity = 512

// profileEntry 是一条分析记录，字段对齐 MongoDB system.profile 文档。
type profileEntry struct {
	ns       string        // 命名空间 "db.coll"（无集合时为 "db"）
	op       string        // 操作/命令名
	millis   int64         // 执行耗时（毫秒）
	ts       time.Time     // 记录时间
	command  bson.D        // 原始命令文档（便于回溯）
	duration time.Duration // 精确耗时
}

// profiler 管理分析级别、慢命令阈值与内存 profile 缓冲，并发安全。
type profiler struct {
	mu       sync.Mutex
	level    int            // 当前分析级别（0/1/2）
	slowMS   int64          // 慢命令阈值（毫秒）
	capacity int            // 环形缓冲容量
	entries  []profileEntry // 最近记录（环形）
}

// newProfiler 创建分析器，默认级别 0、阈值 100ms。
func newProfiler() *profiler {
	return &profiler{level: profileOff, slowMS: defaultSlowMS, capacity: defaultProfileCapacity}
}

// setLevel 设置分析级别与慢命令阈值。slowMS<=0 时保持原阈值不变。
// 返回设置前的旧级别与旧阈值（对齐 MongoDB profile 命令的响应语义）。
func (p *profiler) setLevel(level int, slowMS int64) (oldLevel int, oldSlowMS int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	oldLevel, oldSlowMS = p.level, p.slowMS
	p.level = level
	if slowMS > 0 {
		p.slowMS = slowMS
	}
	return oldLevel, oldSlowMS
}

// status 返回当前分析级别与阈值。
func (p *profiler) status() (level int, slowMS int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.level, p.slowMS
}

// record 依据分析级别与耗时决定是否记录一条命令。
//   - 级别 0：从不记录；
//   - 级别 1：仅当 duration 超过 slowMS 阈值时记录；
//   - 级别 2：全部记录。
func (p *profiler) record(ns, op string, cmd bson.D, duration time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.level == profileOff {
		return
	}
	millis := duration.Milliseconds()
	if p.level == profileSlow && millis < p.slowMS {
		return
	}
	p.entries = append(p.entries, profileEntry{
		ns: ns, op: op, millis: millis, ts: time.Now(), command: cmd, duration: duration,
	})
	if len(p.entries) > p.capacity {
		p.entries = p.entries[len(p.entries)-p.capacity:]
	}
}

// query 返回属于指定数据库的分析记录（按记录时间升序），供读取 system.profile 使用。
// dbName 为 "" 时返回全部记录。
func (p *profiler) query(dbName string) []bson.M {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]bson.M, 0, len(p.entries))
	for _, e := range p.entries {
		if dbName != "" && dbOfNS(e.ns) != dbName {
			continue
		}
		out = append(out, bson.M{
			"op":      e.op,
			"ns":      e.ns,
			"millis":  e.millis,
			"ts":      e.ts,
			"command": commandToM(e.command),
		})
	}
	return out
}

// dbOfNS 提取命名空间的数据库名部分（"db.coll" -> "db"，"db" -> "db"）。
func dbOfNS(ns string) string {
	for i := 0; i < len(ns); i++ {
		if ns[i] == '.' {
			return ns[:i]
		}
	}
	return ns
}

// commandToM 将命令文档转换为 bson.M，便于作为 system.profile 记录的一部分返回。
func commandToM(cmd bson.D) bson.M {
	m := make(bson.M, len(cmd))
	for _, e := range cmd {
		m[e.Key] = e.Value
	}
	return m
}

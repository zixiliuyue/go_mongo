// Package engine 的健康检查提供者实现。
//
// 该文件让 Engine 实现 monitor.HealthProvider 接口（通过鸭子类型，不直接依赖
// monitor 包，避免引入包依赖循环），供 HTTP `/health` 端点聚合展示引擎子系统状态。
package engine

// HealthName 返回该组件在健康检查中的名称。
func (e *Engine) HealthName() string { return "engine" }

// HealthCheck 返回引擎的健康状态与细节。
//
// 判定逻辑：引擎存活即视为 healthy（存储损坏等致命错误会在启动阶段暴露）。
// detail 汇报可供运维参考的运行时信息：复制角色（primary/secondary）、
// 各缓存（计划缓存 / 文档解码缓存）的命中统计。
func (e *Engine) HealthCheck() (healthy bool, detail map[string]any) {
	detail = map[string]any{
		"role": e.roleName(),
	}
	if e.planCache != nil {
		hits, misses, size := e.planCache.Stats()
		detail["plan_cache"] = map[string]any{"hits": hits, "misses": misses, "size": size}
	}
	if e.docCache != nil {
		hits, misses, size := e.docCache.Stats()
		detail["doc_cache"] = map[string]any{"hits": hits, "misses": misses, "size": size}
	}
	// 引擎本身无致命降级判断项，存活即健康。
	return true, detail
}

// roleName 返回当前复制角色的可读名称。
func (e *Engine) roleName() string {
	if e.IsPrimary() {
		return "primary"
	}
	return "secondary"
}

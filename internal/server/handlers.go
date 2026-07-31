// Package server 的数据操作命令处理器。
//
// 每个处理器从命令文档中提取参数，调用引擎层完成操作，
// 并按 MongoDB 约定组装响应文档（如 insert 返回 n、find 返回 cursor 等）。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/trace"
)

// toBSONM 将任意 bson 文档值统一转换为 bson.M，便于按键访问。
func toBSONM(v any) (bson.M, bool) {
	switch d := v.(type) {
	case bson.M:
		return d, true
	case bson.D:
		m := make(bson.M, len(d))
		for _, e := range d {
			m[e.Key] = e.Value
		}
		return m, true
	case map[string]any:
		return bson.M(d), true
	case nil:
		return bson.M{}, true // 空过滤条件视为匹配全部
	default:
		return nil, false
	}
}

// toArray 将命令中的数组字段统一转换为 []any。
func toArray(v any) ([]any, bool) {
	switch a := v.(type) {
	case bson.A:
		return []any(a), true
	case []any:
		return a, true
	default:
		return nil, false
	}
}

// handleInsert 处理 insert 命令：{insert: <coll>, documents: [...]}。
func (s *Server) handleInsert(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "缺少集合名"))
	}

	docsVal := lookup(ctx.command, "documents")
	arr, ok := toArray(docsVal)
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "documents 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	inserted := 0
	for _, item := range arr {
		doc, ok := toBSONM(item)
		if !ok {
			return insertResultWithError(inserted, errs.New(errs.CodeBadValue, "文档格式非法"))
		}
		if _, err := collection.InsertOne(doc); err != nil {
			return insertResultWithError(inserted, err)
		}
		inserted++
	}
	// 满足 writeConcern{j:true} 的持久化保证：确认前强制刷盘。
	if err := s.applyJournalConcern(ctx); err != nil {
		return errorResponse(err)
	}
	return bson.D{{Key: "n", Value: int32(inserted)}, {Key: "ok", Value: 1.0}}
}

// journalRequested 判定命令的 writeConcern 是否要求 journaling（j:true）。
func journalRequested(cmd bson.D) bool {
	wc, ok := toBSONM(lookup(cmd, "writeConcern"))
	if !ok {
		return false
	}
	j, ok := wc["j"]
	if !ok {
		return false
	}
	switch v := j.(type) {
	case bool:
		return v
	case int32:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	default:
		return false
	}
}

// applyJournalConcern 在命令请求 writeConcern{j:true} 时强制刷盘，
// 提供“确认即已落盘”的 journaling 持久化保证。未请求时为无操作。
func (s *Server) applyJournalConcern(ctx *commandContext) error {
	if !journalRequested(ctx.command) {
		return nil
	}
	return ctx.engine.SyncJournal()
}

// insertResultWithError 在部分插入成功后携带写错误信息返回。
func insertResultWithError(n int, err error) bson.D {
	return bson.D{
		{Key: "n", Value: int32(n)},
		{Key: "writeErrors", Value: bson.A{bson.D{
			{Key: "index", Value: int32(n)},
			{Key: "code", Value: int32(errs.CodeOf(err))},
			{Key: "errmsg", Value: err.Error()},
		}}},
		{Key: "ok", Value: 1.0},
	}
}

// handleFind 处理 find 命令：
// {find: <coll>, filter: {...}, sort: {...}, skip: N, limit: N, projection: {...}}。
// 结果以 cursor.firstBatch 形式返回，cursor id 固定为 0（一次性返回，无分页游标）。
func (s *Server) handleFind(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	// system.profile 是虚拟集合：从分析器内存缓冲读取慢查询记录。
	if collName == "system.profile" {
		return s.handleFindProfile(ctx)
	}

	filter, ok := toBSONM(lookup(ctx.command, "filter"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "filter 必须是文档"))
	}
	sortFields, err := parseSort(lookup(ctx.command, "sort"))
	if err != nil {
		return errorResponse(err)
	}
	projection, ok := toBSONM(lookup(ctx.command, "projection"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "projection 必须是文档"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	// 追踪：为引擎查询开子 span（挂到 dispatch 根 span 下），定位查询阶段耗时。
	_, qspan := trace.StartSpan(ctx.traceCtx, "engine.find")
	qspan.SetAttr("ns", ctx.namespace(collName))
	docs, err := collection.FindWith(engine.FindOptions{
		Filter:     filter,
		Sort:       sortFields,
		Skip:       intFromCommand(lookup(ctx.command, "skip")),
		Limit:      intFromCommand(lookup(ctx.command, "limit")),
		Projection: projection,
	})
	qspan.SetAttr("returned", len(docs))
	qspan.End()
	if err != nil {
		return errorResponse(err)
	}

	ns := ctx.namespace(collName)
	// 按 batchSize 切分：首批随 find 返回，剩余部分登记为服务端游标供 getMore 拉取。
	batchSize := batchSizeFromCommand(lookup(ctx.command, "batchSize"))
	first, cursorID := s.makeFirstBatch(ns, docs, batchSize)

	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: cursorID},
			{Key: "ns", Value: ns},
			{Key: "firstBatch", Value: first},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// makeFirstBatch 将全量结果按 batchSize 切分为首批，并在有剩余时登记游标。
// 返回首批文档数组与 cursorID（无剩余时为 0）。
func (s *Server) makeFirstBatch(ns string, docs []bson.M, batchSize int) (bson.A, int64) {
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	firstCount := len(docs)
	if firstCount > batchSize {
		firstCount = batchSize
	}

	first := make(bson.A, 0, firstCount)
	for _, d := range docs[:firstCount] {
		first = append(first, d)
	}

	var cursorID int64
	if firstCount < len(docs) {
		// 复制剩余部分，交由游标管理器持有。
		remaining := make([]bson.M, len(docs)-firstCount)
		copy(remaining, docs[firstCount:])
		cursorID = s.cursors.register(ns, remaining)
	}
	return first, cursorID
}

// batchSizeFromCommand 从命令中提取 batchSize；未指定或非正数时返回 0（由调用方取默认值）。
func batchSizeFromCommand(v any) int {
	n := intFromCommand(v)
	if n < 0 {
		return 0
	}
	return n
}

// handleGetMore 处理 getMore 命令：{getMore: <cursorId>, collection: <coll>, batchSize: N}。
// 从服务端游标取下一批文档；游标耗尽后 id 归 0，不存在的游标返回 CursorNotFound。
func (s *Server) handleGetMore(ctx *commandContext) bson.D {
	cursorID := int64FromCommand(lookup(ctx.command, "getMore"))
	collName, _ := lookup(ctx.command, "collection").(string)
	batchSize := batchSizeFromCommand(lookup(ctx.command, "batchSize"))

	// 变更流长驻游标：增量拉取新事件，永不耗尽（cursor.id 保持非零）。
	if watchBatch, ok := s.cursors.nextWatchBatch(cursorID, batchSize); ok {
		next := make(bson.A, 0, len(watchBatch))
		for _, d := range watchBatch {
			next = append(next, d)
		}
		return bson.D{
			{Key: "cursor", Value: bson.D{
				{Key: "id", Value: cursorID},
				{Key: "ns", Value: ctx.namespace(collName)},
				{Key: "nextBatch", Value: next},
			}},
			{Key: "ok", Value: 1.0},
		}
	}

	batch, exhausted, ok := s.cursors.nextBatch(cursorID, batchSize)
	if !ok {
		return errorResponse(errs.Newf(errs.CodeCursorNotFound, "游标不存在或已耗尽: %d", cursorID))
	}

	next := make(bson.A, 0, len(batch))
	for _, d := range batch {
		next = append(next, d)
	}
	// 耗尽后返回 id=0，通知客户端无需再拉取。
	respID := cursorID
	if exhausted {
		respID = 0
	}
	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: respID},
			{Key: "ns", Value: ctx.namespace(collName)},
			{Key: "nextBatch", Value: next},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// handleKillCursors 处理 killCursors 命令：{killCursors: <coll>, cursors: [<id>...]}。
// 返回成功删除的 cursorsKilled 与未找到的 cursorsNotFound，兼容 MongoDB 响应结构。
func (s *Server) handleKillCursors(ctx *commandContext) bson.D {
	arr, ok := toArray(lookup(ctx.command, "cursors"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "cursors 必须是数组"))
	}

	killed := bson.A{}
	notFound := bson.A{}
	for _, item := range arr {
		id := int64FromCommand(item)
		if s.cursors.kill(id) {
			killed = append(killed, id)
		} else {
			notFound = append(notFound, id)
		}
	}
	return bson.D{
		{Key: "cursorsKilled", Value: killed},
		{Key: "cursorsNotFound", Value: notFound},
		{Key: "cursorsAlive", Value: bson.A{}},
		{Key: "cursorsUnknown", Value: bson.A{}},
		{Key: "ok", Value: 1.0},
	}
}

// int64FromCommand 从命令值中提取 int64，兼容 int32/int64/float64/int。
func int64FromCommand(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int32:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	default:
		return 0
	}
}

// parseSort 将命令中的 sort 规格（{field: 1|-1, ...}）解析为引擎排序字段列表。
// 因 OP_MSG 解码得到的是有序的 bson.D，这里保留字段顺序作为多级排序键的优先级。
func parseSort(v any) ([]engine.SortField, error) {
	if v == nil {
		return nil, nil
	}
	var fields []engine.SortField
	switch spec := v.(type) {
	case bson.D:
		for _, e := range spec {
			fields = append(fields, engine.SortField{Field: e.Key, Order: intFromCommand(e.Value)})
		}
	case bson.M:
		for k, val := range spec {
			fields = append(fields, engine.SortField{Field: k, Order: intFromCommand(val)})
		}
	default:
		return nil, errs.New(errs.CodeBadValue, "sort 必须是文档")
	}
	return fields, nil
}

// handleUpdate 处理 update 命令：{update: <coll>, updates: [{q, u, multi}]}。
func (s *Server) handleUpdate(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	arr, ok := toArray(lookup(ctx.command, "updates"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "updates 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	total := 0
	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "更新项格式非法"))
		}
		q, _ := toBSONM(spec["q"])
		u, _ := toBSONM(spec["u"])
		multi, _ := spec["multi"].(bool)

		var n int
		var err error
		if multi {
			n, err = collection.UpdateMany(q, u)
		} else {
			n, err = collection.UpdateOne(q, u)
		}
		if err != nil {
			return errorResponse(err)
		}
		total += n
	}
	if err := s.applyJournalConcern(ctx); err != nil {
		return errorResponse(err)
	}
	return bson.D{
		{Key: "n", Value: int32(total)},
		{Key: "nModified", Value: int32(total)},
		{Key: "ok", Value: 1.0},
	}
}

// handleDelete 处理 delete 命令：{delete: <coll>, deletes: [{q, limit}]}。
func (s *Server) handleDelete(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	arr, ok := toArray(lookup(ctx.command, "deletes"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "deletes 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	total := 0
	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "删除项格式非法"))
		}
		q, _ := toBSONM(spec["q"])
		// limit=0 表示删除全部匹配，limit=1 表示只删一条（MongoDB 约定）。
		limit := intFromCommand(spec["limit"])

		var n int
		var err error
		if limit == 1 {
			n, err = collection.DeleteOne(q)
		} else {
			n, err = collection.DeleteMany(q)
		}
		if err != nil {
			return errorResponse(err)
		}
		total += n
	}
	if err := s.applyJournalConcern(ctx); err != nil {
		return errorResponse(err)
	}
	return bson.D{{Key: "n", Value: int32(total)}, {Key: "ok", Value: 1.0}}
}

// handleCount 处理 count 命令：{count: <coll>, query: {...}}。
func (s *Server) handleCount(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	filter, _ := toBSONM(lookup(ctx.command, "query"))
	collection := ctx.engine.Collection(ctx.namespace(collName))
	n, err := collection.Count(filter)
	if err != nil {
		return errorResponse(err)
	}
	return bson.D{{Key: "n", Value: int32(n)}, {Key: "ok", Value: 1.0}}
}

// handleAggregate 处理 aggregate 命令：
// {aggregate: <coll>, pipeline: [ {$stage: <spec>}, ... ], cursor: {...}}。
// 结果以 cursor.firstBatch 形式返回（与 find 一致），并按 batchSize 分批登记游标。
func (s *Server) handleAggregate(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	arr, ok := toArray(lookup(ctx.command, "pipeline"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "pipeline 必须是数组"))
	}
	stages := make([]bson.M, 0, len(arr))
	for _, item := range arr {
		stage, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "pipeline 阶段必须是文档"))
		}
		stages = append(stages, stage)
	}

	// 变更流：管道以 $changeStream 开头时，开启长驻游标而非执行普通聚合。
	if isChangeStreamPipeline(stages) {
		return s.handleChangeStream(ctx)
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	docs, err := collection.Aggregate(stages)
	if err != nil {
		return errorResponse(err)
	}

	ns := ctx.namespace(collName)
	batchSize := aggregateBatchSize(lookup(ctx.command, "cursor"))
	first, cursorID := s.makeFirstBatch(ns, docs, batchSize)

	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: cursorID},
			{Key: "ns", Value: ns},
			{Key: "firstBatch", Value: first},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// aggregateBatchSize 从 aggregate 命令的 cursor 选项中提取 batchSize；缺省返回 0。
func aggregateBatchSize(v any) int {
	spec, ok := toBSONM(v)
	if !ok {
		return 0
	}
	return batchSizeFromCommand(spec["batchSize"])
}

// intFromCommand 从命令值中提取整数，兼容 int32/int64/float64/int。
func intFromCommand(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

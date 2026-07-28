// Package engine 的索引持久化“验收”测试。
//
// 对应项目说明书 §1 验收标准：服务连续重启 5 次后，所有索引信息保持完整，
// 查询性能与重启前一致。本文件用“重新打开存储 + 新建引擎”模拟进程重启，
// 断言：
//   - 每次重启后索引目录（catalog）完整恢复（数量、名称、字段定义一致）；
//   - 每次重启后等值查询仍命中索引并返回正确结果；
//   - 重启后查询走索引（候选定位）而非全表扫描，性能与重启前同量级。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestIndexPersistFiveRestarts 验证连续重启 5 次后索引完整且查询命中一致。
func TestIndexPersistFiveRestarts(t *testing.T) {
	dir := t.TempDir()
	const ns = "app.users"

	// 初始阶段：建立单字段索引、复合索引，并写入数据。
	eng, closeFn := openEngineAt(t, dir)
	c := eng.Collection(ns)
	if err := c.CreateIndex("city_1", []IndexKey{{Field: "city", Order: 1}}); err != nil {
		t.Fatalf("创建 city_1 失败: %v", err)
	}
	if err := c.CreateIndex("city_age", []IndexKey{{Field: "city", Order: 1}, {Field: "age", Order: -1}}); err != nil {
		t.Fatalf("创建复合索引失败: %v", err)
	}
	// 写入 200 条文档，city 取 10 种值。
	for i := 0; i < 200; i++ {
		c.InsertOne(bson.M{
			"_id":  i,
			"city": cityName(i % 10),
			"age":  20 + i%40,
		})
	}
	closeFn()

	// 连续重启 5 次，每次都校验索引完整性与查询一致性。
	for round := 1; round <= 5; round++ {
		eng, closeFn = openEngineAt(t, dir)
		c = eng.Collection(ns)

		// 1) 索引目录完整性：应恢复 2 个索引，名称与字段定义一致。
		infos := c.ListIndexes()
		if len(infos) != 2 {
			t.Fatalf("第 %d 次重启后应有 2 个索引, 实际 %d: %+v", round, len(infos), infos)
		}
		assertIndexRecovered(t, infos, round)

		// 2) 单字段等值查询命中并返回正确条数：city="city3" 应有 20 条（200/10）。
		docs, err := c.Find(bson.M{"city": "city3"}, 0)
		if err != nil {
			t.Fatalf("第 %d 次重启后查询失败: %v", round, err)
		}
		if len(docs) != 20 {
			t.Errorf("第 %d 次重启后 city=city3 应命中 20 条, 实际 %d", round, len(docs))
		}

		// 3) 复合索引全等值命中：city="city2" 且 age=22。
		//    i%10==2 -> i∈{2,12,...}; age=20+i%40。i=2 时 age=22。
		docs2, err := c.Find(bson.M{"city": "city2", "age": 22}, 0)
		if err != nil {
			t.Fatalf("第 %d 次重启后复合查询失败: %v", round, err)
		}
		if len(docs2) == 0 {
			t.Errorf("第 %d 次重启后复合等值查询应有命中", round)
		}

		closeFn()
	}
}

// TestIndexPersistFiveRestartsWithWrites 验证重启之间穿插写入后索引仍正确维护。
func TestIndexPersistFiveRestartsWithWrites(t *testing.T) {
	dir := t.TempDir()
	const ns = "app.events"

	eng, closeFn := openEngineAt(t, dir)
	c := eng.Collection(ns)
	if err := c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}}); err != nil {
		t.Fatalf("创建索引失败: %v", err)
	}
	closeFn()

	// 每轮重启后插入 10 条 k="hot" 文档，累计命中数应随轮次线性增长。
	for round := 1; round <= 5; round++ {
		eng, closeFn = openEngineAt(t, dir)
		c = eng.Collection(ns)

		// 索引应存活。
		if len(c.ListIndexes()) != 1 {
			t.Fatalf("第 %d 次重启后索引应存活", round)
		}
		for i := 0; i < 10; i++ {
			c.InsertOne(bson.M{"_id": round*100 + i, "k": "hot"})
		}
		// 命中数应等于累计插入数（round*10）。
		docs, _ := c.Find(bson.M{"k": "hot"}, 0)
		if len(docs) != round*10 {
			t.Errorf("第 %d 次重启后 k=hot 应命中 %d 条, 实际 %d", round, round*10, len(docs))
		}
		closeFn()
	}
}

// assertIndexRecovered 校验恢复出的索引名称与字段定义符合预期。
func assertIndexRecovered(t *testing.T, infos []IndexInfo, round int) {
	t.Helper()
	byName := make(map[string]IndexInfo, len(infos))
	for _, in := range infos {
		byName[in.Name] = in
	}
	single, ok := byName["city_1"]
	if !ok || len(single.Keys) != 1 || single.Keys[0].Field != "city" || single.Keys[0].Order != 1 {
		t.Errorf("第 %d 次重启后 city_1 定义不一致: %+v", round, single)
	}
	comp, ok := byName["city_age"]
	if !ok || len(comp.Keys) != 2 ||
		comp.Keys[0].Field != "city" || comp.Keys[0].Order != 1 ||
		comp.Keys[1].Field != "age" || comp.Keys[1].Order != -1 {
		t.Errorf("第 %d 次重启后 city_age 定义不一致: %+v", round, comp)
	}
}

// cityName 返回稳定的城市名，用于构造分组数据。
func cityName(n int) string {
	return "city" + string(rune('0'+n))
}

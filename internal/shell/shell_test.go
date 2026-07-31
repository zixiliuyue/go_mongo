// Package shell 的命令解析单元测试。
package shell

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// cmdName 返回命令文档的首键（命令名）。
func cmdName(d bson.D) string {
	if len(d) == 0 {
		return ""
	}
	return d[0].Key
}

// fieldOf 返回命令文档中某键的值。
func fieldOf(d bson.D, key string) any {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

// TestParseLocalCommands 验证本地命令（help/use/空行）。
func TestParseLocalCommands(t *testing.T) {
	s := NewSession()

	// 空行：无命令、无本地文本。
	r, err := s.Parse("   ")
	if err != nil || r.Command != nil || r.Local != "" {
		t.Fatalf("空行应返回空结果: %+v %v", r, err)
	}

	// help：返回本地帮助文本。
	r, _ = s.Parse("help")
	if r.Command != nil || r.Local == "" {
		t.Fatal("help 应返回本地帮助文本")
	}

	// use：切换数据库。
	r, err = s.Parse("use mydb")
	if err != nil || s.DB != "mydb" {
		t.Fatalf("use 应切换数据库，实际 DB=%s err=%v", s.DB, err)
	}
	if r.Local == "" {
		t.Fatal("use 应返回提示文本")
	}

	// use 缺参数应报错。
	if _, err := s.Parse("use"); err == nil {
		t.Fatal("use 缺参数应报错")
	}
}

// TestParsePingAndShow 验证 ping/show dbs/show collections 生成正确命令。
func TestParsePingAndShow(t *testing.T) {
	s := NewSession()

	r, _ := s.Parse("ping")
	if cmdName(r.Command) != "ping" {
		t.Fatalf("ping 命令名错误: %v", r.Command)
	}

	r, _ = s.Parse("show dbs")
	if cmdName(r.Command) != "listDatabases" {
		t.Fatalf("show dbs 应映射为 listDatabases: %v", r.Command)
	}
	if fieldOf(r.Command, "$db") != "admin" {
		t.Fatal("listDatabases 应发往 admin 库")
	}

	r, _ = s.Parse("show collections")
	if cmdName(r.Command) != "listCollections" {
		t.Fatalf("show collections 应映射为 listCollections: %v", r.Command)
	}
}

// TestParseFind 验证 db.coll.find(filter) 解析。
func TestParseFind(t *testing.T) {
	s := NewSession()
	s.DB = "shop"

	// 无参数 find。
	r, err := s.Parse("db.users.find()")
	if err != nil {
		t.Fatalf("find() 解析失败: %v", err)
	}
	if cmdName(r.Command) != "find" || fieldOf(r.Command, "find") != "users" {
		t.Fatalf("find 命令构造错误: %v", r.Command)
	}
	if fieldOf(r.Command, "$db") != "shop" {
		t.Fatal("find 应带当前数据库 shop")
	}

	// 带 JSON filter 的 find。
	r, err = s.Parse(`db.users.find({"age": 18})`)
	if err != nil {
		t.Fatalf("带 filter 的 find 解析失败: %v", err)
	}
	filter, ok := fieldOf(r.Command, "filter").(bson.D)
	if !ok || len(filter) != 1 || filter[0].Key != "age" {
		t.Fatalf("filter 解析错误: %v", fieldOf(r.Command, "filter"))
	}
}

// TestParseInsertOne 验证 insertOne(doc) 解析。
func TestParseInsertOne(t *testing.T) {
	s := NewSession()
	r, err := s.Parse(`db.users.insertOne({"name": "alice", "age": 30})`)
	if err != nil {
		t.Fatalf("insertOne 解析失败: %v", err)
	}
	if cmdName(r.Command) != "insert" {
		t.Fatalf("insertOne 应映射为 insert: %v", r.Command)
	}
	docs, ok := fieldOf(r.Command, "documents").(bson.A)
	if !ok || len(docs) != 1 {
		t.Fatalf("documents 构造错误: %v", fieldOf(r.Command, "documents"))
	}
}

// TestParseInsertOneMissingDoc 验证 insertOne 缺文档报错。
func TestParseInsertOneMissingDoc(t *testing.T) {
	s := NewSession()
	if _, err := s.Parse("db.users.insertOne()"); err == nil {
		t.Fatal("insertOne 缺文档应报错")
	}
}

// TestParseCountAndDelete 验证 count/deleteOne 解析。
func TestParseCountAndDelete(t *testing.T) {
	s := NewSession()

	r, _ := s.Parse("db.t.count()")
	if cmdName(r.Command) != "count" {
		t.Fatalf("count 命令构造错误: %v", r.Command)
	}

	r, err := s.Parse(`db.t.deleteOne({"_id": 1})`)
	if err != nil {
		t.Fatalf("deleteOne 解析失败: %v", err)
	}
	if cmdName(r.Command) != "delete" {
		t.Fatalf("deleteOne 应映射为 delete: %v", r.Command)
	}
	deletes, ok := fieldOf(r.Command, "deletes").(bson.A)
	if !ok || len(deletes) != 1 {
		t.Fatalf("deletes 构造错误: %v", fieldOf(r.Command, "deletes"))
	}
}

// TestParseInvalidJSON 验证非法 JSON 参数报错。
func TestParseInvalidJSON(t *testing.T) {
	s := NewSession()
	if _, err := s.Parse("db.t.find({not json})"); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

// TestParseUnknownCommand 验证无法识别的命令报错。
func TestParseUnknownCommand(t *testing.T) {
	s := NewSession()
	if _, err := s.Parse("frobnicate the widget"); err == nil {
		t.Fatal("未知命令应报错")
	}
	if _, err := s.Parse("db.t.explode()"); err == nil {
		t.Fatal("不支持的集合方法应报错")
	}
}

// TestFormatResponse 验证响应渲染为可读文本。
func TestFormatResponse(t *testing.T) {
	out := FormatResponse(bson.D{{Key: "ok", Value: 1.0}, {Key: "n", Value: 3}})
	if out == "" {
		t.Fatal("响应渲染不应为空")
	}
}

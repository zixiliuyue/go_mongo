package engine

import (
	"fmt"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// benchCollection 创建用于基准测试的集合。
func benchCollection(b *testing.B) *Collection {
	b.Helper()
	store, err := storage.Open(storage.Options{Dir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	return New(store, nil).Collection("bench.coll")
}

// BenchmarkInsertOne 测量单文档插入吞吐。
func BenchmarkInsertOne(b *testing.B) {
	c := benchCollection(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.InsertOne(bson.M{"i": i, "name": "value"}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFindByID 测量按 _id 精确查询的性能。
func BenchmarkFindByID(b *testing.B) {
	c := benchCollection(b)
	// 预填充 1000 条数据。
	ids := make([]string, 1000)
	for i := 0; i < 1000; i++ {
		ids[i] = fmt.Sprintf("id-%d", i)
		c.InsertOne(bson.M{"_id": ids[i], "v": i})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.FindOne(bson.M{"_id": ids[i%1000]}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFindWithFilter 测量带比较操作符的过滤查询性能。
func BenchmarkFindWithFilter(b *testing.B) {
	c := benchCollection(b)
	for i := 0; i < 1000; i++ {
		c.InsertOne(bson.M{"age": i % 100})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Find(bson.M{"age": bson.M{"$gte": 50}}, 0); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkUpdateOne 测量单文档更新性能。
func BenchmarkUpdateOne(b *testing.B) {
	c := benchCollection(b)
	c.InsertOne(bson.M{"_id": "target", "count": 0})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.UpdateOne(bson.M{"_id": "target"}, bson.M{"$inc": bson.M{"count": 1}}); err != nil {
			b.Fatal(err)
		}
	}
}

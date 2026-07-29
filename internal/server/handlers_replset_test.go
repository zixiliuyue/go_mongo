// Package server 的复制集命令与从节点写保护端到端测试。
//
// 覆盖：hello 反映角色可写性、replSetGetStatus 返回状态、replSetStepUp/StepDown
// 切换角色、从节点写命令被拒绝、以及 stepDown 参数校验。
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestHelloReflectsRole 验证 hello 响应随复制角色变化。
func TestHelloReflectsRole(t *testing.T) {
	s := newTestServer(t)

	// 默认主节点：可写。
	resp := s.DispatchCommand(bson.D{{Key: "hello", Value: 1}})
	if respValue(resp, "isWritablePrimary") != true {
		t.Fatalf("主节点 hello 应 isWritablePrimary=true: %+v", resp)
	}
	if respValue(resp, "replRole") != "primary" {
		t.Fatalf("主节点 replRole 应为 primary: %+v", resp)
	}

	// 降级后：只读。
	s.engine.Demote()
	resp2 := s.DispatchCommand(bson.D{{Key: "hello", Value: 1}})
	if respValue(resp2, "isWritablePrimary") != false || respValue(resp2, "readOnly") != true {
		t.Fatalf("从节点 hello 应 isWritablePrimary=false readOnly=true: %+v", resp2)
	}
}

// TestReplSetGetStatus 验证 replSetGetStatus 返回角色状态。
func TestReplSetGetStatus(t *testing.T) {
	s := newTestServer(t)
	resp := s.DispatchCommand(bson.D{{Key: "replSetGetStatus", Value: 1}, {Key: "$db", Value: "admin"}})
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("replSetGetStatus 应成功: %+v", resp)
	}
	if respValue(resp, "myState") != int32(1) {
		t.Fatalf("默认应为 primary（myState=1）: %+v", resp)
	}
}

// TestReplSetStepUpDown 验证手动提升/降级命令切换角色。
func TestReplSetStepUpDown(t *testing.T) {
	s := newTestServer(t)

	// 降级：主节点降级需 force 或 seconds。
	noArg := s.DispatchCommand(bson.D{{Key: "replSetStepDown", Value: 0}, {Key: "$db", Value: "admin"}})
	if respValue(noArg, "ok") != 0.0 {
		t.Fatalf("无参数降级主节点应报错: %+v", noArg)
	}

	// 带 force 降级成功。
	down := s.DispatchCommand(bson.D{{Key: "replSetStepDown", Value: 0}, {Key: "force", Value: true}, {Key: "$db", Value: "admin"}})
	if respValue(down, "ok") != 1.0 {
		t.Fatalf("force 降级应成功: %+v", down)
	}
	if s.engine.IsPrimary() {
		t.Fatal("降级后不应为主节点")
	}

	// 从节点此时应拒绝写。
	wr := s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})
	if respValue(wr, "ok") != 1.0 {
		// insert 命令的部分成功响应里 writeErrors 会体现错误；这里用 count 校验未写入更稳妥。
	}
	cnt := s.DispatchCommand(bson.D{{Key: "count", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "query", Value: bson.D{}}})
	if respValue(cnt, "n") != int32(0) {
		t.Fatalf("从节点写应被拒绝，集合应为空: %+v", cnt)
	}

	// 提升回主节点后应可写。
	up := s.DispatchCommand(bson.D{{Key: "replSetStepUp", Value: 1}, {Key: "$db", Value: "admin"}})
	if respValue(up, "ok") != 1.0 {
		t.Fatalf("stepUp 应成功: %+v", up)
	}
	if !s.engine.IsPrimary() {
		t.Fatal("提升后应为主节点")
	}
	wr2 := s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})
	if respValue(wr2, "n") != int32(1) {
		t.Fatalf("提升为主后应可写: %+v", wr2)
	}
}

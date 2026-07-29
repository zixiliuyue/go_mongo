// Package server 的握手与元信息命令响应。
//
// MongoDB 驱动在连接建立后会发送 hello/isMaster 进行能力协商，
// 这里返回一份最小可用的能力描述，使标准驱动能够正常完成握手。
package server

import (
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/gomongo/godb/internal/engine"
)

// maxWireVersion 声明支持的最高线路协议版本。
// 取值 17 对应 MongoDB 6.0，可让现代驱动使用 OP_MSG 与本服务器通信。
const maxWireVersion = 17

// helloResponse 构造 hello/isMaster 的握手响应。
//
// 响应中的可写性字段依据引擎的复制角色动态给出：主节点 isWritablePrimary=true、
// readOnly=false；从节点则相反，使驱动能据此把写请求路由到主节点、把读请求发往从节点。
func helloResponse(eng *engine.Engine) bson.D {
	now := primitive.NewDateTimeFromTime(time.Now())
	writable := eng == nil || eng.IsPrimary()
	role := "primary"
	if eng != nil {
		role = eng.Role().String()
	}
	return bson.D{
		{Key: "ismaster", Value: writable},          // 兼容旧字段名
		{Key: "isWritablePrimary", Value: writable}, // 新字段名：是否可写主节点
		{Key: "maxBsonObjectSize", Value: int32(16 * 1024 * 1024)},
		{Key: "maxMessageSizeBytes", Value: int32(48 * 1024 * 1024)},
		{Key: "maxWriteBatchSize", Value: int32(100000)},
		{Key: "localTime", Value: now},
		{Key: "minWireVersion", Value: int32(0)},
		{Key: "maxWireVersion", Value: int32(maxWireVersion)},
		{Key: "readOnly", Value: !writable},
		{Key: "replRole", Value: role}, // 扩展字段：暴露节点复制角色
		{Key: "ok", Value: 1.0},
	}
}

// buildInfoResponse 返回服务器版本信息，部分驱动会据此调整行为。
func buildInfoResponse() bson.D {
	return bson.D{
		{Key: "version", Value: "6.0.0-godb"},
		{Key: "gitVersion", Value: "godb"},
		{Key: "versionArray", Value: bson.A{int32(6), int32(0), int32(0), int32(0)}},
		{Key: "ok", Value: 1.0},
	}
}

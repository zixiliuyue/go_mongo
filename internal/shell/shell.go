// Package shell 实现 godb 内置交互式客户端（godb shell）的核心逻辑。
//
// 背景与动机：
//
//	此前使用 godb 必须依赖外部 mongosh。内置一个最小交互式客户端，让项目自包含、
//	便于学习——既演示如何从“客户端侧”使用 MongoDB 线路协议（OP_MSG 编解码），
//	也提供一个可直接上手的 REPL。
//
// 分层：本包只负责“把用户输入的一行命令解析为 BSON 命令文档（bson.D）”与“通过连接
// 收发一条命令”，不直接耦合终端输入（readline 由 cmd 层负责），从而使解析逻辑可单测。
//
// 支持的命令语法（最小可用子集）：
//
//	help                         打印帮助
//	ping                         测试连通性
//	use <db>                     切换当前数据库
//	show dbs                     列出数据库（listDatabases）
//	show collections             列出当前库的集合（listCollections）
//	db.<coll>.find(<filter?>)    查询（filter 为可选 JSON）
//	db.<coll>.insertOne(<doc>)   插入一个文档（doc 为 JSON）
//	db.<coll>.count(<filter?>)   计数
//	db.<coll>.deleteOne(<filter>)删除一个匹配文档
package shell

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// Session 持有交互会话的可变状态（当前数据库名）。
type Session struct {
	DB string // 当前数据库（use 命令切换），默认 "test"
}

// NewSession 创建默认数据库为 "test" 的会话。
func NewSession() *Session {
	return &Session{DB: "test"}
}

// collCallRe 匹配形如 db.<coll>.<method>(<args>) 的调用。
var collCallRe = regexp.MustCompile(`^db\.([A-Za-z_][\w.]*)\.(\w+)\((.*)\)$`)

// ParseResult 描述一次解析结果。
type ParseResult struct {
	Command bson.D // 要发送给服务器的命令文档（含 $db）
	Local   string // 若为本地命令（help/use 等），此处为要打印的文本；此时 Command 为 nil
}

// Parse 把用户输入的一行文本解析为命令。
//
//   - 本地命令（help/use/空行）不产生网络命令，返回 Local 文本或空结果；
//   - 服务器命令返回带 $db 的 bson.D，供上层发送。
func (s *Session) Parse(line string) (*ParseResult, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return &ParseResult{}, nil
	}

	// 本地命令。
	switch {
	case line == "help":
		return &ParseResult{Local: helpText}, nil
	case line == "ping":
		return &ParseResult{Command: bson.D{{Key: "ping", Value: 1}, {Key: "$db", Value: s.DB}}}, nil
	case line == "show dbs" || line == "show databases":
		return &ParseResult{Command: bson.D{{Key: "listDatabases", Value: 1}, {Key: "$db", Value: "admin"}}}, nil
	case line == "show collections":
		return &ParseResult{Command: bson.D{{Key: "listCollections", Value: 1}, {Key: "$db", Value: s.DB}}}, nil
	case strings.HasPrefix(line, "use "):
		db := strings.TrimSpace(strings.TrimPrefix(line, "use "))
		if db == "" {
			return nil, errs.New(errs.CodeBadValue, "use 需要数据库名")
		}
		s.DB = db
		return &ParseResult{Local: "已切换到数据库 " + db}, nil
	}

	// 集合方法调用：db.<coll>.<method>(<args>)。
	if m := collCallRe.FindStringSubmatch(line); m != nil {
		return s.parseCollCall(m[1], m[2], strings.TrimSpace(m[3]))
	}

	return nil, errs.Newf(errs.CodeBadValue, "无法识别的命令: %q（输入 help 查看用法）", line)
}

// parseCollCall 解析集合方法调用并构造对应命令文档。
func (s *Session) parseCollCall(coll, method, args string) (*ParseResult, error) {
	switch method {
	case "find":
		filter, err := parseOptionalDoc(args)
		if err != nil {
			return nil, err
		}
		return &ParseResult{Command: bson.D{
			{Key: "find", Value: coll},
			{Key: "filter", Value: filter},
			{Key: "$db", Value: s.DB},
		}}, nil
	case "count":
		filter, err := parseOptionalDoc(args)
		if err != nil {
			return nil, err
		}
		return &ParseResult{Command: bson.D{
			{Key: "count", Value: coll},
			{Key: "query", Value: filter},
			{Key: "$db", Value: s.DB},
		}}, nil
	case "insertOne":
		doc, err := parseRequiredDoc(args)
		if err != nil {
			return nil, err
		}
		return &ParseResult{Command: bson.D{
			{Key: "insert", Value: coll},
			{Key: "documents", Value: bson.A{doc}},
			{Key: "$db", Value: s.DB},
		}}, nil
	case "deleteOne":
		filter, err := parseRequiredDoc(args)
		if err != nil {
			return nil, err
		}
		return &ParseResult{Command: bson.D{
			{Key: "delete", Value: coll},
			{Key: "deletes", Value: bson.A{bson.D{
				{Key: "q", Value: filter},
				{Key: "limit", Value: 1},
			}}},
			{Key: "$db", Value: s.DB},
		}}, nil
	default:
		return nil, errs.Newf(errs.CodeBadValue, "不支持的集合方法: %s", method)
	}
}

// parseOptionalDoc 解析可选的 JSON 文档参数；空参数返回空文档 {}。
func parseOptionalDoc(args string) (bson.D, error) {
	if args == "" {
		return bson.D{}, nil
	}
	return parseRequiredDoc(args)
}

// parseRequiredDoc 解析必填的 JSON 文档参数为 bson.D（保持字段顺序）。
func parseRequiredDoc(args string) (bson.D, error) {
	if args == "" {
		return nil, errs.New(errs.CodeBadValue, "缺少文档参数")
	}
	// 先用标准 JSON 解析校验，再转成 bson.D。
	var raw map[string]any
	if err := json.Unmarshal([]byte(args), &raw); err != nil {
		return nil, errs.Newf(errs.CodeBadValue, "参数不是合法 JSON: %v", err)
	}
	d := make(bson.D, 0, len(raw))
	for k, v := range raw {
		d = append(d, bson.E{Key: k, Value: v})
	}
	return d, nil
}

// helpText 是 help 命令输出的用法说明。
const helpText = `godb shell 命令:
  help                          显示本帮助
  ping                          测试与服务器的连通性
  use <db>                      切换当前数据库
  show dbs                      列出所有数据库
  show collections              列出当前库的集合
  db.<coll>.find(<filter?>)     查询文档（filter 为可选 JSON）
  db.<coll>.count(<filter?>)    统计文档数
  db.<coll>.insertOne(<doc>)    插入一个文档（doc 为 JSON）
  db.<coll>.deleteOne(<filter>) 删除一个匹配文档
  exit / quit                   退出`

// FormatResponse 将服务器响应文档渲染为可读文本（供 REPL 打印）。
func FormatResponse(resp bson.D) string {
	m := make(bson.M, len(resp))
	for _, e := range resp {
		m[e.Key] = e.Value
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", m)
	}
	return string(b)
}

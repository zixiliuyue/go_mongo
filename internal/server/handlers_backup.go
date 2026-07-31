// Package server 的备份 / 恢复命令处理器。
//
// 命令语义（管理命令，通常在 admin 库执行）：
//
//	{ backup: 1, out: "<服务器端文件路径>" }
//	  → 将整库一致快照写入服务器本地文件，返回 { ok:1, documents, bytes, out }。
//
//	{ restore: 1, in: "<服务器端文件路径>" }
//	  → 从服务器本地备份文件恢复数据（覆盖写），返回 { ok:1, documents, bytes, in }。
//
// 设计说明：out/in 是服务器本地文件路径（非通过线路传输大文件），这与 mongodump/
// mongorestore 的“服务器侧落地”思路一致，避免把整库塞进一次命令响应。路径安全由部署
// 环境的文件系统权限保证（见 SECURITY.md）。
package server

import (
	"os"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// handleBackup 处理 backup 命令：把当前数据一致快照写入 out 指定的服务器本地文件。
func (s *Server) handleBackup(ctx *commandContext) bson.D {
	out, ok := lookup(ctx.command, "out").(string)
	if !ok || out == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "backup 需要字符串参数 out（输出文件路径）"))
	}

	f, err := os.Create(out)
	if err != nil {
		return errorResponse(errs.Wrap(err, errs.CodeInternalError, "创建备份文件失败"))
	}
	// 使用具名返回以便在 defer 中妥善处理 Close 错误。
	stats, berr := ctx.engine.Backup(f)
	if cerr := f.Close(); cerr != nil && berr == nil {
		berr = errs.Wrap(cerr, errs.CodeInternalError, "关闭备份文件失败")
	}
	if berr != nil {
		return errorResponse(berr)
	}

	return bson.D{
		{Key: "ok", Value: 1.0},
		{Key: "documents", Value: int64(stats.Documents)},
		{Key: "bytes", Value: int64(stats.Bytes)},
		{Key: "out", Value: out},
	}
}

// handleRestore 处理 restore 命令：从 in 指定的服务器本地备份文件恢复数据。
func (s *Server) handleRestore(ctx *commandContext) bson.D {
	in, ok := lookup(ctx.command, "in").(string)
	if !ok || in == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "restore 需要字符串参数 in（输入文件路径）"))
	}

	f, err := os.Open(in)
	if err != nil {
		return errorResponse(errs.Wrap(err, errs.CodeBadValue, "打开备份文件失败"))
	}
	stats, rerr := ctx.engine.Restore(f)
	f.Close()
	if rerr != nil {
		return errorResponse(rerr)
	}

	return bson.D{
		{Key: "ok", Value: 1.0},
		{Key: "documents", Value: int64(stats.Documents)},
		{Key: "bytes", Value: int64(stats.Bytes)},
		{Key: "in", Value: in},
	}
}

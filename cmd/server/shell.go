// godb 内置交互式客户端（REPL）入口。
//
// 通过 `godb shell [addr]` 启动：连接服务器后进入读取-求值-打印循环（REPL），
// 把用户输入的一行命令交给 internal/shell 解析为 BSON 命令并发送，打印响应。
// 使用标准库 bufio 实现最小行编辑（逐行读取），不引入第三方 readline 依赖。
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/gomongo/godb/internal/shell"
)

// runShell 连接到 addr 并运行交互式 REPL，直到用户输入 exit/quit 或 EOF。
func runShell(addr string) error {
	client, err := shell.Dial(addr, 5*time.Second)
	if err != nil {
		return err
	}
	defer client.Close()

	fmt.Printf("已连接到 godb (%s)。输入 help 查看用法，exit 退出。\n", addr)
	sess := shell.NewSession()
	reader := bufio.NewReader(os.Stdin)

	for {
		fmt.Printf("%s> ", sess.DB)
		line, err := reader.ReadString('\n')
		if err != nil {
			// EOF（Ctrl-D）：正常退出。
			fmt.Println()
			return nil
		}
		line = strings.TrimSpace(line)
		if line == "exit" || line == "quit" {
			return nil
		}

		res, perr := sess.Parse(line)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "错误: %v\n", perr)
			continue
		}
		// 本地命令（help/use/空行）：直接打印本地文本。
		if res.Command == nil {
			if res.Local != "" {
				fmt.Println(res.Local)
			}
			continue
		}
		// 发送命令并打印响应。
		resp, rerr := client.Run(res.Command)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "请求失败: %v\n", rerr)
			continue
		}
		fmt.Println(shell.FormatResponse(resp))
	}
}

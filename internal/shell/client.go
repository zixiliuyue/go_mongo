// Package shell 的网络客户端：通过 TCP + OP_MSG 与 godb 服务器收发命令。
package shell

import (
	"net"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/wire"
)

// Client 是一个最小的 godb 客户端连接。
type Client struct {
	conn net.Conn
}

// Dial 连接到指定地址的 godb 服务器。
func Dial(addr string, timeout time.Duration) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "连接服务器失败")
	}
	return &Client{conn: conn}, nil
}

// Run 发送一条命令并返回服务器响应文档。
func (c *Client) Run(cmd bson.D) (bson.D, error) {
	req, err := wire.EncodeOpMsg(0, cmd)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "编码命令失败")
	}
	if _, err := c.conn.Write(req); err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "发送命令失败")
	}
	msg, err := wire.ReadMessage(c.conn)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "读取响应失败")
	}
	resp, err := wire.DecodeOpMsg(msg.Body)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "解码响应失败")
	}
	return resp, nil
}

// Close 关闭底层连接。
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

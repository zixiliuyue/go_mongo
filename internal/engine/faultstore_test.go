// Package engine 的故障注入存储，用于覆盖复合写操作的错误分支。
//
// faultStore 包装一个真实 Store，可按需让 Put / Delete / Get 返回错误，
// 从而在单元测试中触发 famRemove/famUpdate/insertLocked/bulkDelete 等的
// 存储失败路径，验证错误能被正确传播。
package engine

import (
	"errors"

	"github.com/gomongo/godb/internal/storage"
)

// faultStore 是可注入故障的 Store 装饰器。
type faultStore struct {
	inner    Store
	failPut  bool // 为 true 时 Put 返回错误
	failDel  bool // 为 true 时 Delete 返回错误
	failScan bool // 为 true 时 Scan 返回错误
}

func (f *faultStore) Get(key []byte) ([]byte, error) { return f.inner.Get(key) }

func (f *faultStore) Put(key, value []byte) error {
	if f.failPut {
		return errors.New("注入的 Put 故障")
	}
	return f.inner.Put(key, value)
}

func (f *faultStore) Delete(key []byte) error {
	if f.failDel {
		return errors.New("注入的 Delete 故障")
	}
	return f.inner.Delete(key)
}

func (f *faultStore) Scan(fn func(kv storage.KeyValue) error) error {
	if f.failScan {
		return errors.New("注入的 Scan 故障")
	}
	return f.inner.Scan(fn)
}

func (f *faultStore) Sync() error { return f.inner.Sync() }

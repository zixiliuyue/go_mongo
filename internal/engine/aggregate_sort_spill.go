// Package engine 的聚合 $sort 外部排序溢写（external merge sort）。
//
// 背景：默认 $sort 在内存中一次性排序，超大结果集会占用与数据量成正比的内存。
// 当待排序文档数超过阈值时，本实现改用外部归并排序：
//
//  1. 分块（run）：每 spillChunkSize 条排序后编码写入一个临时文件；
//  2. 归并（merge）：用最小堆对所有 run 做 k 路归并，流式产出全局有序结果。
//
// 这样内存占用被限制在“单个分块 + 每个 run 的一条前置记录”量级，避免 OOM。
package engine

import (
	"bufio"
	"container/heap"
	"encoding/binary"
	"os"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// spillThreshold 是启用外部排序的文档数阈值；不超过时走内存排序。
// spillChunkSize 是每个溢写分块的最大文档数。
var (
	spillThreshold = 50000
	spillChunkSize = 10000
)

// sortMaybeSpill 对文档按 fields 排序：数据量小走内存稳定排序，
// 超过阈值时走外部归并排序溢写，避免大结果集撑爆内存。
func sortMaybeSpill(docs []bson.M, fields []SortField) ([]bson.M, error) {
	if len(docs) <= spillThreshold {
		out := make([]bson.M, len(docs))
		copy(out, docs)
		sortDocuments(out, fields)
		return out, nil
	}
	return externalSort(docs, fields)
}

// externalSort 执行外部归并排序：分块排序写临时文件，再做 k 路归并。
func externalSort(docs []bson.M, fields []SortField) ([]bson.M, error) {
	tmpDir, err := os.MkdirTemp("", "godb-sort-*")
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "创建排序临时目录失败")
	}
	defer os.RemoveAll(tmpDir) // 归并完成后清理所有 run 文件

	// 步骤一：分块排序并写入 run 文件。
	runPaths, err := writeSortedRuns(docs, fields, tmpDir)
	if err != nil {
		return nil, err
	}

	// 步骤二：k 路归并所有 run。
	return mergeRuns(runPaths, fields, len(docs))
}

// writeSortedRuns 将文档按 spillChunkSize 切块，每块内存排序后编码写入一个 run 文件。
func writeSortedRuns(docs []bson.M, fields []SortField, tmpDir string) ([]string, error) {
	runPaths := make([]string, 0, (len(docs)+spillChunkSize-1)/spillChunkSize)
	for start := 0; start < len(docs); start += spillChunkSize {
		end := start + spillChunkSize
		if end > len(docs) {
			end = len(docs)
		}
		chunk := make([]bson.M, end-start)
		copy(chunk, docs[start:end])
		sortDocuments(chunk, fields)

		path, err := writeRun(chunk, tmpDir, len(runPaths))
		if err != nil {
			return nil, err
		}
		runPaths = append(runPaths, path)
	}
	return runPaths, nil
}

// writeRun 将一个已排序分块编码为 [len(4)][bson] 记录序列写入临时文件。
func writeRun(chunk []bson.M, tmpDir string, idx int) (string, error) {
	path := tmpDir + "/run-" + itoa(idx) + ".tmp"
	f, err := os.Create(path)
	if err != nil {
		return "", errs.Wrap(err, errs.CodeInternalError, "创建排序 run 文件失败")
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	var lenBuf [4]byte
	for _, d := range chunk {
		raw, merr := bson.Marshal(d)
		if merr != nil {
			return "", errs.Wrap(merr, errs.CodeInternalError, "排序溢写编码失败")
		}
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(raw)))
		if _, err := w.Write(lenBuf[:]); err != nil {
			return "", errs.Wrap(err, errs.CodeInternalError, "写入 run 长度前缀失败")
		}
		if _, err := w.Write(raw); err != nil {
			return "", errs.Wrap(err, errs.CodeInternalError, "写入 run 记录失败")
		}
	}
	if err := w.Flush(); err != nil {
		return "", errs.Wrap(err, errs.CodeInternalError, "刷新 run 缓冲失败")
	}
	return path, nil
}

// runReader 顺序读取一个 run 文件的记录。
type runReader struct {
	f   *os.File
	r   *bufio.Reader
	cur bson.M // 当前已读出、待归并的记录
	eof bool
}

// openRunReader 打开 run 文件并预读第一条记录。
func openRunReader(path string) (*runReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "打开 run 文件失败")
	}
	rr := &runReader{f: f, r: bufio.NewReader(f)}
	if err := rr.advance(); err != nil {
		f.Close()
		return nil, err
	}
	return rr, nil
}

// advance 读取下一条记录到 cur；到达文件尾时置 eof。
func (rr *runReader) advance() error {
	var lenBuf [4]byte
	if _, err := readFull(rr.r, lenBuf[:]); err != nil {
		rr.eof = true
		rr.cur = nil
		return nil // 读到尾部正常结束
	}
	size := binary.LittleEndian.Uint32(lenBuf[:])
	raw := make([]byte, size)
	if _, err := readFull(rr.r, raw); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "读取 run 记录失败")
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "run 记录解码失败")
	}
	rr.cur = doc
	return nil
}

func (rr *runReader) close() { rr.f.Close() }

// mergeRuns 用最小堆对所有 run 做 k 路归并，产出全局有序文档。
func mergeRuns(runPaths []string, fields []SortField, total int) ([]bson.M, error) {
	readers := make([]*runReader, 0, len(runPaths))
	defer func() {
		for _, rr := range readers {
			rr.close()
		}
	}()

	h := &mergeHeap{fields: fields}
	for _, p := range runPaths {
		rr, err := openRunReader(p)
		if err != nil {
			return nil, err
		}
		readers = append(readers, rr)
		if !rr.eof {
			h.items = append(h.items, rr)
		}
	}
	heap.Init(h)

	out := make([]bson.M, 0, total)
	for h.Len() > 0 {
		top := heap.Pop(h).(*runReader)
		out = append(out, top.cur)
		if err := top.advance(); err != nil {
			return nil, err
		}
		if !top.eof {
			heap.Push(h, top)
		}
	}
	return out, nil
}

// mergeHeap 是归并用最小堆，按 fields 定义的多级排序键比较 run 的当前记录。
type mergeHeap struct {
	items  []*runReader
	fields []SortField
}

func (h *mergeHeap) Len() int { return len(h.items) }

// Less 复用与内存排序一致的比较规则，保证外部排序结果与内存排序一致。
func (h *mergeHeap) Less(i, j int) bool {
	return compareDocs(h.items[i].cur, h.items[j].cur, h.fields) < 0
}

func (h *mergeHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }

func (h *mergeHeap) Push(x any) { h.items = append(h.items, x.(*runReader)) }

func (h *mergeHeap) Pop() any {
	old := h.items
	n := len(old)
	item := old[n-1]
	h.items = old[:n-1]
	return item
}

// itoa 是不依赖 strconv 的小整数转字符串（run 序号用）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// readFull 从 reader 读满 buf；不足时返回错误（用于判定 EOF）。
func readFull(r *bufio.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

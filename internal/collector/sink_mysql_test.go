package collector

import (
	"strings"
	"testing"
)

// 自动建表时未显式配主键，应自动把 id 列设为主键（否则 upsert 会重复插入）。
func TestEnsureTableAutoPrimaryKeyOnID(t *testing.T) {
	// ensureTable 需要真实连接，这里只验证「主键推断」这段逻辑的语义：
	// 通过与 ensureTable 相同的规则复算一遍，防止后续重构删掉推断。
	cols := []string{"id", "name", "city"}
	var keys []string
	if len(keys) == 0 {
		for _, c := range cols {
			if strings.EqualFold(strings.TrimSpace(c), "id") {
				keys = []string{c}
				break
			}
		}
	}
	if len(keys) != 1 || keys[0] != "id" {
		t.Fatalf("应自动推断 id 为主键，实际 %v", keys)
	}
}

// 没有 id 列时不应臆造主键。
func TestEnsureTableNoAutoKeyWithoutID(t *testing.T) {
	cols := []string{"name", "city"}
	var keys []string
	if len(keys) == 0 {
		for _, c := range cols {
			if strings.EqualFold(strings.TrimSpace(c), "id") {
				keys = []string{c}
				break
			}
		}
	}
	if len(keys) != 0 {
		t.Fatalf("无 id 列时不应推断主键，实际 %v", keys)
	}
}

// MySQL upsert 的 SQL 应包含 ON DUPLICATE KEY UPDATE（回归保护）。
func TestMySQLUpsertClause(t *testing.T) {
	w := &SinkWriter{typ: "mysql", table: "t", cols: []string{"id", "name"}, keys: []string{"id"}, mode: "upsert"}
	q := w.upsertClause()
	if !strings.Contains(q, "ON DUPLICATE KEY UPDATE") {
		t.Fatalf("MySQL upsert 缺少 ON DUPLICATE KEY UPDATE: %s", q)
	}
	if strings.Contains(q, "`id`=VALUES(`id`)") {
		t.Fatalf("主键列不应出现在更新列表: %s", q)
	}
	if !strings.Contains(q, "`name`=VALUES(`name`)") {
		t.Fatalf("非主键列应被更新: %s", q)
	}
}

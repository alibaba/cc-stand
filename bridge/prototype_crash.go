package bridge

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// 只供原型：逐个落库点验证「提交之后立刻崩溃再启动」。设了 CC_STAND_C0_COMMIT_LOG 才生效，
// 平时写库连接就是原来的 sql.Open。每次提交在日志里追加一行「谁提交了什么」；如果 <日志>.kill 里
// 写的正是这一行，就在提交返回之前杀掉自己的进程。主干不带这个文件。
const prototypeCommitLogEnv = "CC_STAND_C0_COMMIT_LOG"

func openWriterDB(dbPath string) (*sql.DB, error) {
	path := os.Getenv(prototypeCommitLogEnv)
	if path == "" {
		return sql.Open("sqlite", dbPath)
	}
	plain, err := sql.Open("sqlite", "")
	if err != nil {
		return nil, err
	}
	base := plain.Driver()
	if err := plain.Close(); err != nil {
		return nil, err
	}
	return sql.OpenDB(crashConnector{base: base, dsn: dbPath, log: &commitLog{path: path}}), nil
}

type crashConnector struct {
	base driver.Driver
	dsn  string
	log  *commitLog
}

func (c crashConnector) Driver() driver.Driver { return c.base }

func (c crashConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	inner, ok := conn.(sqliteConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("bridge: SQLite 驱动缺少崩溃注入需要的接口")
	}
	return &crashConn{sqliteConn: inner, log: c.log}, nil
}

type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// crashConn 记下一次事务里写过哪些表。写库只有一条连接，database/sql 保证它同一时刻只有一个使用者。
type crashConn struct {
	sqliteConn
	log    *commitLog
	inTx   bool
	writes []string
}

func (c *crashConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.sqliteConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx, c.writes = true, nil
	return &crashTx{Tx: tx, conn: c}, nil
}

func (c *crashConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.sqliteConn.ExecContext(ctx, query, args)
	if err == nil {
		c.wrote(query, args)
	}
	return result, err
}

func (c *crashConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.sqliteConn.QueryContext(ctx, query, args)
	if err == nil {
		c.wrote(query, args)
	}
	return rows, err
}

func (c *crashConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.sqliteConn.PrepareContext(ctx, query)
	if err == nil {
		c.wrote(query, nil)
	}
	return stmt, err
}

func (c *crashConn) wrote(query string, args []driver.NamedValue) {
	write := describeWrite(query, args)
	if write == "" {
		return
	}
	if !c.inTx {
		c.log.committed([]string{write})
		return
	}
	if !slices.Contains(c.writes, write) {
		c.writes = append(c.writes, write)
	}
}

type crashTx struct {
	driver.Tx
	conn *crashConn
}

func (t *crashTx) Commit() error {
	err := t.Tx.Commit()
	writes := t.conn.writes
	t.conn.inTx, t.conn.writes = false, nil
	if err == nil && len(writes) > 0 {
		t.conn.log.committed(writes)
	}
	return err
}

func (t *crashTx) Rollback() error {
	t.conn.inTx, t.conn.writes = false, nil
	return t.Tx.Rollback()
}

var writeStatement = regexp.MustCompile(`(?is)^\s*(?:INSERT(?:\s+OR\s+\w+)?\s+INTO|REPLACE\s+INTO|UPDATE|DELETE\s+FROM)\s+([a-z_]+)`)

var inboxIndexTables = []string{"round_message_ids", "todo_intent_index", "action_plan_index", "mission_link_index", "reaction_pending_index"}

// describeWrite 只取表名、状态和台账种类，不带正文，日志里不会有消息内容。
func describeWrite(query string, args []driver.NamedValue) string {
	match := writeStatement.FindStringSubmatch(query)
	if match == nil {
		return ""
	}
	table := match[1]
	if slices.Contains(inboxIndexTables, table) {
		return "" // 跟着 inbox 一起重写的索引，标签里不重复列
	}
	text := func(i int) string {
		if i >= len(args) {
			return ""
		}
		switch v := args[i].Value.(type) {
		case string:
			return v
		case []byte:
			return string(v)
		}
		return ""
	}
	switch table {
	case "mission_ledger":
		if strings.HasPrefix(strings.TrimSpace(query), "UPDATE") {
			return table + "(round)" // 登记起了哪一轮；参数里只有 ID，每次都不同
		}
		return table + "(" + text(1) + ")"
	case "inbox":
		var item struct {
			Status   string            `json:"status"`
			Approved bool              `json:"action_plan_approved"`
			Listen   *json.RawMessage  `json:"listen"`
			Event    *json.RawMessage  `json:"mission_event"`
			Attempts []json.RawMessage `json:"action_attempts"`
		}
		if json.Unmarshal([]byte(text(1)), &item) != nil {
			return table
		}
		parts := []string{item.Status}
		if item.Listen != nil {
			parts = append(parts, "listen")
		}
		if item.Event != nil {
			parts = append(parts, "event")
		}
		if item.Approved {
			parts = append(parts, "approved")
		}
		for _, raw := range item.Attempts {
			var attempt struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(raw, &attempt)
			parts = append(parts, "attempt="+attempt.Status)
		}
		return table + "(" + strings.Join(parts, ",") + ")"
	}
	return table
}

type commitLog struct {
	mu   sync.Mutex
	path string
	seen map[string]int
}

func (l *commitLog) committed(writes []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	label := commitCaller() + " | " + strings.Join(writes, " ")
	if l.seen == nil {
		l.seen = map[string]int{}
	}
	l.seen[label]++ // 同一处会提交多次，带上这个进程里的第几次才指得准
	label += " #" + strconv.Itoa(l.seen[label])
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, err = f.WriteString(label + "\n")
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		panic("prototype commit log: " + err.Error())
	}
	want, err := os.ReadFile(l.path + ".kill")
	if err != nil || strings.TrimSpace(string(want)) != label {
		return
	}
	_ = os.Remove(l.path + ".kill")
	self, err := os.FindProcess(os.Getpid())
	if err == nil {
		err = self.Kill()
	}
	if err != nil {
		panic("prototype crash: " + err.Error())
	}
	select {} // 等信号到达；锁一直不放，提交的调用方拿不到返回
}

// commitCaller 是提交处往外数的几层 cc-stand 函数名，不含行号，改几行代码不会让标签失效。
// missionPeek 是两种长轮询共用的一层，跳过它才看得出是续租还是等回答。
func commitCaller() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var names []string
	for {
		frame, more := frames.Next()
		// mutateItem 是 Store 内部共用的一层，跳过它，标签才留得下真正的调用方；missionPeek 同理。
		if at := strings.LastIndex(frame.Function, "/cc-stand/"); at >= 0 && !strings.HasSuffix(frame.File, "prototype_crash.go") &&
			frame.Function[at+len("/cc-stand/"):] != "bridge.(*Store).mutateItem" && !strings.HasSuffix(frame.Function, ").missionPeek") {
			names = append(names, frame.Function[at+len("/cc-stand/"):])
		}
		if !more || len(names) == 4 {
			return strings.Join(names, " < ")
		}
	}
}

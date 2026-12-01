package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func pgBinaryTS(t time.Time) []byte {
	pgEpoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	us := t.UTC().Sub(pgEpoch).Microseconds()
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(us))
	return b[:]
}

func pgBinaryFloat8(f float64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(f))
	return b[:]
}

func writePGMsg(w io.Writer, typ byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:5], uint32(4+len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func writeRowDesc(w io.Writer, cols []struct {
	name string
	oid  uint32
}) error {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint16(len(cols)))
	for _, c := range cols {
		buf.WriteString(c.name)
		buf.WriteByte(0)
		var meta [18]byte
		binary.BigEndian.PutUint32(meta[6:10], c.oid)
		binary.BigEndian.PutUint16(meta[10:12], 8)
		binary.BigEndian.PutUint32(meta[12:16], 0xffffffff)
		buf.Write(meta[:])
	}
	return writePGMsg(w, 'T', buf.Bytes())
}

func writeDataRowBytes(w io.Writer, vals [][]byte) error {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint16(len(vals)))
	for _, v := range vals {
		if v == nil {
			_ = binary.Write(&buf, binary.BigEndian, int32(-1))
			continue
		}
		_ = binary.Write(&buf, binary.BigEndian, int32(len(v)))
		buf.Write(v)
	}
	return writePGMsg(w, 'D', buf.Bytes())
}

func serveFakePGConn(conn net.Conn) {
	defer conn.Close()
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return
		}
		l := int(binary.BigEndian.Uint32(lenBuf[:]))
		if l < 8 {
			return
		}
		rest := make([]byte, l-4)
		if _, err := io.ReadFull(conn, rest); err != nil {
			return
		}
		code := binary.BigEndian.Uint32(rest[:4])
		if code == 80877103 { // SSLRequest
			_, _ = conn.Write([]byte{'N'})
			continue
		}
		if code == 196608 { // Startup v3.0
			_ = writePGMsg(conn, 'R', []byte{0, 0, 0, 0})
			for _, kv := range [][2]string{
				{"server_version", "16.0"},
				{"client_encoding", "UTF8"},
				{"DateStyle", "ISO, MDY"},
				{"TimeZone", "UTC"},
			} {
				var p bytes.Buffer
				p.WriteString(kv[0])
				p.WriteByte(0)
				p.WriteString(kv[1])
				p.WriteByte(0)
				_ = writePGMsg(conn, 'S', p.Bytes())
			}
			var bk [8]byte
			binary.BigEndian.PutUint32(bk[0:4], 1)
			binary.BigEndian.PutUint32(bk[4:8], 1)
			_ = writePGMsg(conn, 'K', bk[:])
			_ = writePGMsg(conn, 'Z', []byte{'I'})
			break
		}
		return
	}

	txState := byte('I')
	stmts := make(map[string]string)
	lastSQL := ""
	pendingRows := [][][]byte(nil)
	pendingTag := "OK\x00"
	prepareResult := func(sql string) {
		low := strings.ToLower(sql)
		if strings.Contains(low, "from console.indexer_state") {
			now := time.Now().UTC()
			pendingRows = [][][]byte{{
				[]byte("spendlogs"), pgBinaryTS(now), pgBinaryTS(now),
				nil, pgBinaryFloat8(0.5), pgBinaryTS(now),
			}}
			pendingTag = "SELECT 1\x00"
		} else if strings.Contains(low, "select now() at time zone") {
			pendingRows = [][][]byte{{pgBinaryTS(time.Now().UTC())}}
			pendingTag = "SELECT 1\x00"
		} else if strings.Contains(low, "from console.schema_version") {
			pendingRows = nil
			pendingTag = "SELECT 0\x00"
		} else {
			pendingRows = nil
			pendingTag = "OK\x00"
		}
	}
	for {
		var typ [1]byte
		if _, err := io.ReadFull(conn, typ[:]); err != nil {
			return
		}
		var lenBuf [4]byte
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return
		}
		l := int(binary.BigEndian.Uint32(lenBuf[:]))
		body := make([]byte, l-4)
		if l > 4 {
			if _, err := io.ReadFull(conn, body); err != nil {
				return
			}
		}
		switch typ[0] {
		case 'X': // Terminate
			return
		case 'Q': // Simple Query
			sql := strings.TrimRight(string(body), "\x00 ")
			low := strings.ToLower(sql)
			if strings.HasPrefix(low, "begin") {
				txState = 'T'
				_ = writePGMsg(conn, 'C', []byte("BEGIN\x00"))
			} else if strings.HasPrefix(low, "commit") {
				txState = 'I'
				_ = writePGMsg(conn, 'C', []byte("COMMIT\x00"))
			} else if strings.HasPrefix(low, "rollback") {
				txState = 'I'
				_ = writePGMsg(conn, 'C', []byte("ROLLBACK\x00"))
			} else if strings.Contains(low, "from console.schema_version") {
				_ = writeRowDesc(conn, []struct {
					name string
					oid  uint32
				}{{"version", 23}})
				_ = writePGMsg(conn, 'C', []byte("SELECT 0\x00"))
			} else {
				_ = writePGMsg(conn, 'C', []byte("OK\x00"))
			}
			_ = writePGMsg(conn, 'Z', []byte{txState})
		case 'P': // Parse
			if idx := bytes.IndexByte(body, 0); idx >= 0 {
				sname := string(body[:idx])
				rest := body[idx+1:]
				if idx2 := bytes.IndexByte(rest, 0); idx2 >= 0 {
					lastSQL = string(rest[:idx2])
					stmts[sname] = lastSQL
				}
			}
			prepareResult(lastSQL)
			_ = writePGMsg(conn, '1', nil)
		case 'B': // Bind
			if idx := bytes.IndexByte(body, 0); idx >= 0 {
				rest := body[idx+1:]
				if idx2 := bytes.IndexByte(rest, 0); idx2 >= 0 {
					sname := string(rest[:idx2])
					if q, ok := stmts[sname]; ok {
						lastSQL = q
					}
				}
			}
			prepareResult(lastSQL)
			_ = writePGMsg(conn, '2', nil)
		case 'C': // Close
			_ = writePGMsg(conn, '3', nil)
		case 'D': // Describe
			low := strings.ToLower(lastSQL)
			if len(body) > 0 && body[0] == 'S' {
				if sname := strings.TrimRight(string(body[1:]), "\x00"); sname != "" {
					if q, ok := stmts[sname]; ok {
						lastSQL = q
						low = strings.ToLower(lastSQL)
					}
				}
				nParams := 0
				for i := 1; i <= 16; i++ {
					if strings.Contains(lastSQL, fmt.Sprintf("$%d", i)) {
						nParams = i
					}
				}
				var pbuf bytes.Buffer
				_ = binary.Write(&pbuf, binary.BigEndian, uint16(nParams))
				for i := 0; i < nParams; i++ {
					_ = binary.Write(&pbuf, binary.BigEndian, uint32(0))
				}
				_ = writePGMsg(conn, 't', pbuf.Bytes())
			}
			if strings.Contains(low, "from console.indexer_state") {
				_ = writeRowDesc(conn, []struct {
					name string
					oid  uint32
				}{
					{"name", 25}, {"watermark", 1184}, {"last_run_at", 1184},
					{"last_error", 25}, {"lag_seconds", 701}, {"newest_log", 1114},
				})
			} else if strings.Contains(low, "select now() at time zone") {
				_ = writeRowDesc(conn, []struct {
					name string
					oid  uint32
				}{{"t", 1114}})
			} else if strings.Contains(low, "from console.schema_version") {
				_ = writeRowDesc(conn, []struct {
					name string
					oid  uint32
				}{{"version", 23}})
			} else {
				_ = writePGMsg(conn, 'n', nil)
			}
			prepareResult(lastSQL)
		case 'E': // Execute
			for _, r := range pendingRows {
				_ = writeDataRowBytes(conn, r)
			}
			_ = writePGMsg(conn, 'C', []byte(pendingTag))
			pendingRows = nil
		case 'S': // Sync
			_ = writePGMsg(conn, 'Z', []byte{txState})
		}
	}
}

func TestBinaryEndToEndSmoke(t *testing.T) {
	// 1. Fake Postgres v3 server
	pgLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen pg: %v", err)
	}
	defer pgLn.Close()
	go func() {
		for {
			c, err := pgLn.Accept()
			if err != nil {
				return
			}
			go serveFakePGConn(c)
		}
	}()

	// 2. Fake LiteLLM server
	litellm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer litellm.Close()

	// 3. Pick ephemeral port for binary HTTP server
	portLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick port: %v", err)
	}
	listenAddr := portLn.Addr().String()
	portLn.Close()

	// 4. Build -trimpath binary into temp dir and launch it
	binPath := filepath.Join(t.TempDir(), "agent-console")
	buildCmd := exec.Command("go", "build", "-trimpath", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	pgPort := pgLn.Addr().(*net.TCPAddr).Port
	dbURL := fmt.Sprintf("postgres://test:test@127.0.0.1:%d/test?sslmode=disable", pgPort)

	env := append(os.Environ(),
		"DATABASE_URL="+dbURL,
		"LITELLM_BASE="+litellm.URL,
		"CONSOLE_API_TOKEN=smoke-token-123",
		"ADMIN_USERS=adminuser",
		"INDEXER_ENABLED=0",
		"CONSOLE_LISTEN="+listenAddr,
	)

	cmd := exec.Command(binPath)
	cmd.Env = env
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start binary: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
			_, _ = cmd.Process.Wait()
		}
	}()

	baseURL := "http://" + listenAddr
	var ready bool
	for i := 0; i < 40; i++ {
		resp, err := http.Get(baseURL + "/api/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("binary did not become ready on %s; logs:\n%s", baseURL, logs.String())
	}

	// Verify -healthcheck flag returns 0
	hc := exec.Command(binPath, "-healthcheck", "-listen", listenAddr)
	if out, err := hc.CombinedOutput(); err != nil {
		t.Fatalf("-healthcheck failed: %v (%s)", err, string(out))
	}

	// Verify / and /static/app.js and protected /api/me
	respRoot, err := http.Get(baseURL + "/")
	if err != nil || respRoot.StatusCode != 200 {
		t.Fatalf("GET /: err=%v resp=%v", err, respRoot)
	}
	respRoot.Body.Close()

	respStatic, err := http.Get(baseURL + "/static/app.js")
	if err != nil || respStatic.StatusCode != 200 {
		t.Fatalf("GET /static/app.js: err=%v resp=%v", err, respStatic)
	}
	respStatic.Body.Close()

	respUnauth, err := http.Get(baseURL + "/api/me")
	if err != nil || respUnauth.StatusCode != 401 {
		t.Fatalf("GET /api/me unauth: err=%v resp=%v", err, respUnauth)
	}
	respUnauth.Body.Close()

	reqAuth, _ := http.NewRequest(http.MethodGet, baseURL+"/api/me", nil)
	reqAuth.Header.Set("Authorization", "Bearer smoke-token-123")
	respAuth, err := (&http.Client{Timeout: 5 * time.Second}).Do(reqAuth)
	if err != nil || respAuth.StatusCode != 200 {
		t.Fatalf("GET /api/me auth: err=%v resp=%v", err, respAuth)
	}
	rawMe, _ := io.ReadAll(respAuth.Body)
	respAuth.Body.Close()
	if !strings.Contains(string(rawMe), `"admin":true`) {
		t.Fatalf("/api/me = %s", string(rawMe))
	}
	_ = strconv.Itoa(pgPort)
}

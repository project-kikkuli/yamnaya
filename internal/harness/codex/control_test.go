package codex

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestSupervisorUsesNativeToolOutputAndRequiresIdleThread(t *testing.T) {
	for _, tc := range []struct {
		name, status            string
		reject, disconnect      bool
		wantTurn, wantUncertain bool
	}{
		{name: "idle", status: "idle", wantTurn: true},
		{name: "busy", status: "active"},
		{name: "unloaded", status: "notLoaded"},
		{name: "rejected", status: "idle", reject: true, wantTurn: true},
		{name: "lost receipt", status: "idle", disconnect: true, wantTurn: true, wantUncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "ym-rpc-test-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			path := filepath.Join(dir, "s")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			received := make(chan []json.RawMessage, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				scanner := bufio.NewScanner(conn)
				var turns []json.RawMessage
				defer func() { received <- turns }()
				for scanner.Scan() {
					var req struct {
						ID     int             `json:"id"`
						Method string          `json:"method"`
						Params json.RawMessage `json:"params"`
					}
					if json.Unmarshal(scanner.Bytes(), &req) != nil {
						return
					}
					var result any = struct{}{}
					switch req.Method {
					case "initialized":
						continue
					case "initialize":
					case "thread/read":
						result = map[string]any{"thread": map[string]any{"id": "thread", "status": map[string]string{"type": tc.status}}}
					case "turn/start":
						turns = append(turns, req.Params)
						if tc.disconnect {
							return
						}
						if tc.reject {
							_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -32602, "message": "unsupported tool output"}})
							continue
						}
						result = map[string]any{"turn": map[string]string{"id": "turn"}}
					}
					if json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": result}) != nil {
						return
					}
				}
			}()
			client, err := ConnectControl(path)
			if err != nil {
				t.Fatal(err)
			}
			err = client.Supervisor("thread", "Review the landed result")
			client.Close()
			turns := <-received
			if (len(turns) > 0) != tc.wantTurn {
				t.Fatalf("turn count %d", len(turns))
			}
			if errors.Is(err, core.ErrSubmissionUncertain) != tc.wantUncertain {
				t.Fatalf("uncertainty: %v", err)
			}
			if tc.name == "idle" && err != nil {
				t.Fatal(err)
			}
			if tc.name != "idle" && err == nil {
				t.Fatal("expected refusal")
			}
			if len(turns) == 0 {
				return
			}
			var params struct {
				Input      []json.RawMessage `json:"input"`
				ToolOutput struct {
					Namespace, Name, Output string
					Retain                  bool
				} `json:"toolOutput"`
				TurnTrigger string `json:"turnTrigger"`
			}
			if err := json.Unmarshal(turns[0], &params); err != nil {
				t.Fatal(err)
			}
			if params.Input == nil || len(params.Input) != 0 || params.ToolOutput.Namespace != "yamnaya" || params.ToolOutput.Name != "supervisor" || params.ToolOutput.Output != "Review the landed result" || !params.ToolOutput.Retain || params.TurnTrigger != "supervisor" {
				t.Fatalf("wrong native action: %s", turns[0])
			}
		})
	}
}

func TestControlConnectionAdmitsOnlyTheOwnersPrivateSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ym-rpc-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := ConnectControl(path); !errors.Is(err, ErrNoControl) {
		t.Fatalf("public endpoint admitted: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ConnectControl(link); !errors.Is(err, ErrNoControl) {
		t.Fatalf("link to a public endpoint admitted: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	initialized := make(chan string, 1)
	go serveWebSocketControl(listener, initialized)
	c, err := ConnectControl(link)
	if err != nil {
		t.Fatalf("link to the owner's private socket, as Codex's shared daemon leaves one, refused: %v", err)
	}
	defer c.Close()
	if got := <-initialized; got != "initialized" {
		t.Fatalf("the daemon heard %q after initialize, want initialized", got)
	}
}

// serveWebSocketControl answers one client as Codex's app-server daemon does: a WebSocket upgrade, then initialize, then it
// reports the method of the next message.
func serveWebSocketControl(l net.Listener, next chan<- string) {
	conn, err := l.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	req, err := http.ReadRequest(r)
	if err != nil {
		return
	}
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	read := func() []byte {
		head := make([]byte, 2)
		if _, err := io.ReadFull(r, head); err != nil {
			return nil
		}
		n := int(head[1] & 0x7f)
		if n == 126 {
			ext := make([]byte, 2)
			io.ReadFull(r, ext)
			n = int(ext[0])<<8 | int(ext[1])
		}
		mask := make([]byte, 4)
		io.ReadFull(r, mask)
		body := make([]byte, n)
		io.ReadFull(r, body)
		for i := range body {
			body[i] ^= mask[i%4]
		}
		return body
	}
	var msg struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
	}
	if json.Unmarshal(read(), &msg) != nil || msg.Method != "initialize" {
		return
	}
	reply := []byte(`{"id":` + fmt.Sprint(msg.ID) + `,"result":{}}`)
	conn.Write(append([]byte{0x81, 0x7e, byte(len(reply) >> 8), byte(len(reply))}, reply...))
	json.Unmarshal(read(), &msg)
	next <- msg.Method
}

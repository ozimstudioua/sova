package panel

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
)

// The second opinion of SOVA Antispam. The filter asks about a doubtful letter
// on a socket that nobody else can reach, one line there and one back; the
// panel hands the question to the module, which has the key of the model.

var (
	antispamSocket = agent.AntispamSocket
	antispamLn     net.Listener
	antispamLnMu   sync.Mutex
)

func (s *Server) antispamListen(ctx context.Context, on bool) {
	antispamLnMu.Lock()
	defer antispamLnMu.Unlock()
	if !on {
		if antispamLn != nil {
			antispamLn.Close()
			antispamLn = nil
		}
		return
	}
	if antispamLn != nil {
		if _, err := os.Stat(antispamSocket); err == nil {
			return
		}
		antispamLn.Close() // the folder was made anew
		antispamLn = nil
	}
	_ = os.Remove(antispamSocket)
	ln, err := net.Listen("unix", antispamSocket)
	if err != nil {
		s.log.Warn("antispam socket", "err", err)
		return
	}
	_ = os.Chmod(antispamSocket, 0o660) // the folder gives it the filter's group
	antispamLn = ln
	go func() {
		slots := make(chan struct{}, 16)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				go func() {
					defer func() { <-slots }()
					s.antispamQuestion(c)
				}()
			default:
				c.Close() // the letter goes on without
			}
		}
	}()
}

func (s *Server) antispamQuestion(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(7 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(c, 256<<10)).ReadBytes('\n')
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	code, out, err := s.moduleCall(ctx, nil, "antispam", "POST", "/ask", line, antispamInternal)
	if err != nil || code != 200 {
		out = []byte(`{"e":"down"}`)
	}
	_, _ = c.Write(append(slices.DeleteFunc(out, func(b byte) bool { return b == '\n' }), '\n'))
}

// antispamKey serves the settings of the model: one key for the server, which
// is the administrators' business. It says whether the request was for it.
func (s *Server) antispamKey(w http.ResponseWriter, r *http.Request, u *User, path string) bool {
	what := r.Method + " " + path
	switch what {
	case "GET config", "PUT config", "DELETE config/keys/openai", "DELETE config/keys/anthropic", "POST models", "GET borrow", "POST borrow":
	default:
		return false
	}
	if !u.IsAdmin() || u.Impersonator != "" {
		apiError(w, 403, "forbidden")
		return true
	}
	if path == "borrow" {
		s.borrowKey("antispam")(w, r)
	} else {
		var body any
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
			if err != nil || !json.Valid(b) {
				apiError(w, 400, "bad_request")
				return true
			}
			body = b
		}
		code, out, err := s.moduleCall(r.Context(), u, "antispam", r.Method, "/"+path, body, antispamInternal)
		if r.Method != http.MethodGet && path != "models" {
			s.audit(r, u, "antispam.key", "", err == nil && code == 200, r.Method)
		}
		if err != nil || !json.Valid(out) {
			apiError(w, 502, "module_down")
			return true
		}
		if code != 200 {
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(out, &e)
			apiError(w, code, e.Error)
			return true
		}
		writeJSON(w, 200, json.RawMessage(out))
	}
	if r.Method != http.MethodGet && path != "models" {
		// The filter asks only while there is a key.
		if err := s.antispamSync(r.Context()); err != nil {
			s.log.Warn("antispam policy", "err", err)
		}
	}
	return true
}

// antispamExplain brings a letter from the mailbox to the module, for a person
// who has asked what the model thinks of it.
func (s *Server) antispamExplain(w http.ResponseWriter, r *http.Request, u *User, path string, world *asWorld, call map[string]any, f *agent.AntispamLearnParams) {
	// The module is not trusted with whose mailbox it is.
	f.Boxes = slices.DeleteFunc(f.Boxes, func(b string) bool { return !world.hasBox(b) })
	var letter agent.AntispamLetterResult
	if len(f.Boxes) > 0 {
		if err := s.agent.CallTimeout(r.Context(), time.Minute, "antispam.letter", f, &letter); err != nil {
			apiError(w, 502, "agent_error", err.Error())
			return
		}
	}
	id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "mail/"), "/ask"), 10, 64)
	code, out, err := s.moduleCall(r.Context(), u, "antispam", "POST", "/explain", map[string]any{"call": call, "id": id, "raw": letter.Raw}, antispamInternal)
	var got struct {
		Error string `json:"error"`
	}
	if err != nil || json.Unmarshal(out, &got) != nil {
		apiError(w, 502, "module_down")
		return
	}
	if code != 200 {
		apiError(w, code, got.Error)
		return
	}
	writeJSON(w, 200, map[string]any{"ai": json.RawMessage(out), "text": len(letter.Raw) > 0})
}

package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const maxLanguageMessage = 8 << 20

// LanguageServer is a single-workspace stdio LSP connection. The caller owns
// the request deadline and calls Close before deleting its workspace.
type LanguageServer struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	in     io.WriteCloser
	out    *bufio.Reader
	id     int

	Capabilities LanguageCapabilities
}

type LanguageCapabilities struct {
	PositionEncoding   string          `json:"positionEncoding"`
	DefinitionProvider json.RawMessage `json:"definitionProvider"`
	ReferencesProvider json.RawMessage `json:"referencesProvider"`
	RenameProvider     json.RawMessage `json:"renameProvider"`
}

func (c LanguageCapabilities) Supports(method string) bool {
	var value json.RawMessage
	switch method {
	case "textDocument/definition":
		value = c.DefinitionProvider
	case "textDocument/references":
		value = c.ReferencesProvider
	case "textDocument/rename":
		value = c.RenameProvider
	}
	return bytes.Equal(value, []byte("true")) || len(value) > 0 && value[0] == '{'
}

// StartLanguageServer starts a server with a caller-selected executable and
// environment and performs the standard LSP initialization handshake.
func StartLanguageServer(ctx context.Context, executable string, args []string, root string, env []string) (*LanguageServer, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, executable, args...)
	configureShellProcess(cmd)
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return interruptShellProcess(cmd)
		}
		return killShellProcess(cmd)
	}
	cmd.Dir, cmd.Env = root, env
	stderr := &cappedWriter{max: 4096}
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	server := &LanguageServer{cmd: cmd, cancel: cancel, in: in, out: bufio.NewReader(out)}
	rootURI := LanguageFileURI(root)
	var initialized struct {
		Capabilities LanguageCapabilities `json:"capabilities"`
	}
	err = server.Call("initialize", map[string]any{
		"processId": os.Getpid(), "rootUri": rootURI,
		"workspaceFolders": []map[string]string{{"uri": rootURI, "name": filepath.Base(root)}},
		"capabilities": map[string]any{
			"general": map[string]any{"positionEncodings": []string{"utf-16", "utf-8"}},
			"workspace": map[string]any{
				"workspaceEdit": map[string]bool{"documentChanges": true},
			},
			"textDocument": map[string]any{"definition": map[string]bool{"linkSupport": true}},
		},
	}, &initialized)
	if err == nil {
		err = server.Notify("initialized", struct{}{})
	}
	if err != nil {
		server.Close()
		if diagnostic := strings.TrimSpace(stderr.String()); diagnostic != "" {
			return nil, fmt.Errorf("initialize language server: %w: %s", err, diagnostic)
		}
		return nil, fmt.Errorf("initialize language server: %w", err)
	}
	server.Capabilities = initialized.Capabilities
	if server.Capabilities.PositionEncoding == "" {
		server.Capabilities.PositionEncoding = "utf-16"
	}
	return server, nil
}

// Close stops the disposable server and waits for its process. Cancellation
// also breaks a pending stdio request when the operation deadline expires.
func (s *LanguageServer) Close() {
	s.cancel()
	_ = s.in.Close()
	_ = s.cmd.Wait()
}

func (s *LanguageServer) Notify(method string, params any) error {
	return s.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (s *LanguageServer) Call(method string, params, result any) error {
	s.id++
	id := s.id
	if err := s.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		raw, err := readLanguageMessage(s.out)
		if err != nil {
			return err
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return err
		}
		if msg.Method != "" {
			if len(msg.ID) != 0 {
				// The server cannot initiate workspace mutations. A client
				// request and its approval are the only edit entry point.
				if err := s.write(map[string]any{
					"jsonrpc": "2.0", "id": msg.ID,
					"error": map[string]any{"code": -32601, "message": "Client method unavailable"},
				}); err != nil {
					return err
				}
			}
			continue
		}
		if string(msg.ID) != strconv.Itoa(id) {
			return errors.New("language server returned an unexpected request ID")
		}
		if msg.Error != nil {
			return fmt.Errorf("language server %s (%d): %s", method, msg.Error.Code, msg.Error.Message)
		}
		return json.Unmarshal(msg.Result, result)
	}
}

func (s *LanguageServer) write(value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(body) > maxLanguageMessage {
		return errors.New("language server request exceeds the message limit")
	}
	if _, err := fmt.Fprintf(s.in, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	_, err = s.in.Write(body)
	return err
}

func readLanguageMessage(r *bufio.Reader) ([]byte, error) {
	length := -1
	for range 24 {
		line, err := r.ReadSlice('\n')
		if err != nil {
			return nil, err
		}
		header := strings.TrimSpace(string(line))
		if header == "" {
			if length < 0 {
				return nil, errors.New("language server response has no content length")
			}
			body := make([]byte, length)
			_, err := io.ReadFull(r, body)
			return body, err
		}
		key, val, ok := strings.Cut(header, ":")
		if ok && strings.EqualFold(key, "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(val))
			if err != nil || n < 0 || n > maxLanguageMessage || length != -1 {
				return nil, errors.New("invalid language server content length")
			}
			length = n
		}
	}
	return nil, errors.New("language server response has too many headers")
}

func LanguageFileURI(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func LanguageFilePath(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" || (parsed.Host != "" && parsed.Host != "localhost") ||
		parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" {
		return "", errors.New("language server location is not a local file URI")
	}
	path := parsed.Path
	if runtime.GOOS == "windows" && len(path) >= 3 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		return "", errors.New("language server location has no absolute file path")
	}
	return filepath.Clean(path), nil
}

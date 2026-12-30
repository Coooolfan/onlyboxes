package e2b

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/api/uuidv4"
)

const (
	envdPort                    = 49983
	envdStartProcedure          = "/process.Process/Start"
	envdSendSignalProcedure     = "/process.Process/SendSignal"
	envdProcessCleanupTimeout   = 3 * time.Second
	envdProcessTagCleanupGrace  = 250 * time.Millisecond
	envdProcessCleanupRetryWait = 25 * time.Millisecond

	connectFlagCompressed = 0x01
	connectFlagEndStream  = 0x02
	connectCodeNotFound   = "not_found"
	maxConnectFrameBytes  = 16 << 20 // 16 MiB
)

type Config struct {
	APIKey                string
	APIURL                string
	Domain                string
	SandboxURL            string
	RequestTimeout        time.Duration
	RestrictPublicTraffic bool
}

type Client struct {
	apiKey                string
	apiURL                string
	domain                string
	sandboxURL            string
	controlHTTP           *http.Client
	sandboxHTTP           *http.Client
	restrictPublicTraffic bool
}

type Sandbox struct {
	ID                 string
	Domain             string
	EnvdVersion        string
	AccessToken        string
	TrafficAccessToken string
}

type SandboxInfo struct {
	ID          string            `json:"sandboxID"`
	State       string            `json:"state"`
	EnvdVersion string            `json:"envdVersion"`
	Metadata    map[string]string `json:"metadata"`
}

type CommandResult struct {
	Stdout          string
	Stderr          string
	ExitCode        int
	StdoutTruncated bool
	StderrTruncated bool
}

type File struct {
	Content  []byte
	MIMEType string
	Size     int64
}

type FileReader struct {
	Body     io.ReadCloser
	MIMEType string
	Size     int64
}

type apiError struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

type HTTPError struct {
	StatusCode int
	Status     string
	Message    string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "E2B API request failed"
	}
	return fmt.Sprintf("E2B API returned %s: %s", e.Status, e.Message)
}

type connectError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *connectError) Error() string {
	if e == nil {
		return "connect error"
	}
	if e.Message != "" && e.Code != "" {
		return e.Code + ": " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

func isConnectNotFound(err error) bool {
	var cerr *connectError
	return errors.As(err, &cerr) && cerr.Code == connectCodeNotFound
}

func NewClient(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, errors.New("E2B API key is required")
	}
	apiURL := strings.TrimRight(strings.TrimSpace(cfg.APIURL), "/")
	if apiURL == "" {
		apiURL = "https://api.e2b.app"
	}
	domain := strings.TrimSpace(cfg.Domain)
	if domain == "" {
		domain = "e2b.app"
	}
	requestTimeout := cfg.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = 60 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ForceAttemptHTTP2 = true
	sandboxTransport := transport.Clone()
	sandboxTransport.DialContext = (&net.Dialer{
		Timeout:   requestTimeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	sandboxTransport.TLSHandshakeTimeout = requestTimeout
	sandboxTransport.ResponseHeaderTimeout = requestTimeout
	return &Client{
		apiKey:      strings.TrimSpace(cfg.APIKey),
		apiURL:      apiURL,
		domain:      domain,
		sandboxURL:  strings.TrimRight(strings.TrimSpace(cfg.SandboxURL), "/"),
		controlHTTP: &http.Client{Transport: transport.Clone(), Timeout: requestTimeout},
		// Envd connection setup and response headers use the configured request
		// timeout. Once headers arrive, streams use the console dispatch context.
		sandboxHTTP:           &http.Client{Transport: sandboxTransport},
		restrictPublicTraffic: cfg.RestrictPublicTraffic,
	}, nil
}

type sandboxResponse struct {
	SandboxID          string  `json:"sandboxID"`
	EnvdVersion        string  `json:"envdVersion"`
	EnvdAccessToken    string  `json:"envdAccessToken"`
	TrafficAccessToken string  `json:"trafficAccessToken"`
	Domain             *string `json:"domain"`
}

func (c *Client) toSandbox(resp sandboxResponse, fallbackID string) (*Sandbox, error) {
	id := strings.TrimSpace(resp.SandboxID)
	if id == "" {
		id = strings.TrimSpace(fallbackID)
	}
	if id == "" {
		return nil, errors.New("E2B create response did not include sandboxID")
	}
	domain := c.domain
	if resp.Domain != nil && strings.TrimSpace(*resp.Domain) != "" {
		domain = strings.TrimSpace(*resp.Domain)
	}
	return &Sandbox{
		ID:                 id,
		Domain:             domain,
		EnvdVersion:        resp.EnvdVersion,
		AccessToken:        resp.EnvdAccessToken,
		TrafficAccessToken: resp.TrafficAccessToken,
	}, nil
}

func (c *Client) CreateWithMetadata(ctx context.Context, template string, timeoutSec int, metadata map[string]string) (*Sandbox, error) {
	template = strings.TrimSpace(template)
	if template == "" {
		return nil, errors.New("E2B template is required")
	}
	if timeoutSec <= 0 {
		return nil, errors.New("E2B sandbox timeout must be positive")
	}
	meta := maps.Clone(metadata)
	if meta == nil {
		meta = map[string]string{}
	}
	body := struct {
		TemplateID          string            `json:"templateID"`
		Timeout             int               `json:"timeout"`
		AutoPause           bool              `json:"autoPause"`
		Secure              bool              `json:"secure"`
		AllowInternetAccess bool              `json:"allow_internet_access"`
		Metadata            map[string]string `json:"metadata"`
		EnvVars             map[string]string `json:"envVars"`
		Network             map[string]bool   `json:"network,omitempty"`
	}{
		TemplateID:          template,
		Timeout:             timeoutSec,
		AutoPause:           false,
		Secure:              true,
		AllowInternetAccess: true,
		Metadata:            meta,
		EnvVars:             map[string]string{},
	}
	if c.restrictPublicTraffic {
		body.Network = map[string]bool{"allowPublicTraffic": false}
	}
	var response sandboxResponse
	if err := c.controlJSON(ctx, http.MethodPost, "/sandboxes", body, &response); err != nil {
		return nil, err
	}
	return c.toSandbox(response, "")
}

func (c *Client) List(ctx context.Context, metadata map[string]string) ([]SandboxInfo, error) {
	query := url.Values{}
	if len(metadata) > 0 {
		keys := slices.Sorted(maps.Keys(metadata))
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, url.QueryEscape(key)+"="+url.QueryEscape(metadata[key]))
		}
		query.Set("metadata", strings.Join(parts, "&"))
	}
	path := "/sandboxes"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var response []SandboxInfo
	if err := c.controlJSON(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func (c *Client) Connect(ctx context.Context, sandboxID string, timeoutSec int) (*Sandbox, error) {
	if timeoutSec <= 0 {
		return nil, errors.New("E2B sandbox timeout must be positive")
	}
	var response sandboxResponse
	path := "/sandboxes/" + url.PathEscape(strings.TrimSpace(sandboxID)) + "/connect"
	err := c.controlJSON(ctx, http.MethodPost, path, struct {
		Timeout int `json:"timeout"`
	}{Timeout: timeoutSec}, &response)
	if isHTTPStatus(err, http.StatusNotFound) {
		return nil, fmt.Errorf("%w: %v", ErrSandboxNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return c.toSandbox(response, sandboxID)
}

func (sandbox *Sandbox) ProxyURL(port int) (string, string, error) {
	if sandbox == nil || strings.TrimSpace(sandbox.ID) == "" {
		return "", "", errors.New("sandbox is required")
	}
	if port < 1 || port > 65535 {
		return "", "", errors.New("sandbox port must be between 1 and 65535")
	}
	domain := strings.TrimSpace(sandbox.Domain)
	if domain == "" || strings.ContainsAny(domain, "/:@?#") {
		return "", "", errors.New("sandbox domain is invalid")
	}
	trafficToken := strings.TrimSpace(sandbox.TrafficAccessToken)
	if trafficToken == "" {
		return "", "", errors.New("sandbox traffic access token is required")
	}
	return "https://" + strconv.Itoa(port) + "-" + sandbox.ID + "." + domain, trafficToken, nil
}

func (c *Client) SetTimeout(ctx context.Context, sandboxID string, timeoutSec int) error {
	if timeoutSec <= 0 {
		return errors.New("E2B sandbox timeout must be positive")
	}
	path := "/sandboxes/" + url.PathEscape(strings.TrimSpace(sandboxID)) + "/timeout"
	err := c.controlJSON(ctx, http.MethodPost, path, struct {
		Timeout int `json:"timeout"`
	}{Timeout: timeoutSec}, nil)
	if isHTTPStatus(err, http.StatusNotFound) {
		return fmt.Errorf("%w: %v", ErrSandboxNotFound, err)
	}
	return err
}

func (c *Client) Kill(ctx context.Context, sandboxID string) error {
	err := c.controlJSON(ctx, http.MethodDelete, "/sandboxes/"+url.PathEscape(strings.TrimSpace(sandboxID)), nil, nil)
	if isHTTPStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

type envdStartRequest struct {
	Process envdProcessConfig `json:"process"`
	Tag     string            `json:"tag,omitempty"`
	Stdin   *bool             `json:"stdin,omitempty"`
}

type envdProcessConfig struct {
	Cmd  string            `json:"cmd"`
	Args []string          `json:"args"`
	Envs map[string]string `json:"envs"`
}

type envdStartResponse struct {
	Event *struct {
		Start *struct {
			PID uint32 `json:"pid"`
		} `json:"start"`
		Data *struct {
			Stdout []byte `json:"stdout"`
			Stderr []byte `json:"stderr"`
		} `json:"data"`
		End *struct {
			ExitCode      *int32 `json:"exitCode"`
			ExitCodeSnake *int32 `json:"exit_code"`
			Exited        bool   `json:"exited"`
			Error         string `json:"error"`
		} `json:"end"`
	} `json:"event"`
}

type envdSendSignalRequest struct {
	Process envdProcessSelector `json:"process"`
	Signal  string              `json:"signal"`
}

type envdProcessSelector struct {
	PID uint32 `json:"pid,omitempty"`
	Tag string `json:"tag,omitempty"`
}

func (c *Client) Run(
	ctx context.Context,
	sandbox *Sandbox,
	command string,
	maxOutputBytes int,
) (result CommandResult, runErr error) {
	if sandbox == nil || strings.TrimSpace(sandbox.ID) == "" {
		return CommandResult{}, errors.New("sandbox is required")
	}
	stdin := false
	tag := "onlyboxes-" + uuidv4.NewString()
	payload, err := json.Marshal(envdStartRequest{
		Process: envdProcessConfig{
			Cmd:  "/bin/bash",
			Args: []string{"-l", "-c", command},
			Envs: map[string]string{},
		},
		Tag:   tag,
		Stdin: &stdin,
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("encode E2B command: %w", err)
	}
	var frame bytes.Buffer
	frame.Grow(5 + len(payload))
	frame.WriteByte(0)
	var sizeBuf [4]byte
	binary.BigEndian.PutUint32(sizeBuf[:], uint32(len(payload)))
	frame.Write(sizeBuf[:])
	frame.Write(payload)

	endpoint := c.sandboxBaseURL(sandbox) + envdStartProcedure
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &frame)
	if err != nil {
		return CommandResult{}, fmt.Errorf("start E2B command: %w", err)
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Keepalive-Ping-Interval", "50")
	applyConnectTimeoutHeader(ctx, req.Header)
	c.applySandboxHeaders(req.Header, sandbox)

	resp, err := c.sandboxHTTP.Do(req)
	if err != nil {
		return CommandResult{}, fmt.Errorf("start E2B command: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		err := connectResponseError(resp)
		resp.Body.Close()
		if isConnectNotFound(err) {
			return CommandResult{}, fmt.Errorf("%w: %v", ErrSandboxNotFound, err)
		}
		return CommandResult{}, fmt.Errorf("start E2B command: %w", err)
	}
	mediaType, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaErr != nil || !strings.EqualFold(mediaType, "application/connect+json") {
		resp.Body.Close()
		return CommandResult{}, fmt.Errorf("start E2B command: unexpected response content-type %q", resp.Header.Get("Content-Type"))
	}
	contentEncoding := resp.Header.Get("Connect-Content-Encoding")

	var pid uint32
	ended := false
	defer func() {
		if ended || errors.Is(runErr, ErrSandboxNotFound) {
			return
		}
		if err := c.stopProcess(sandbox, pid, tag); err != nil {
			if runErr == nil {
				runErr = fmt.Errorf("stop incomplete E2B command: %w", err)
				return
			}
			runErr = fmt.Errorf("%w; stop incomplete E2B command: %v", runErr, err)
		}
	}()
	defer resp.Body.Close()

	var stdout, stderr limitedBuffer
	stdout.limit = maxOutputBytes
	stderr.limit = maxOutputBytes
	for {
		flags, msgBytes, err := readConnectFrame(resp.Body, contentEncoding)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return CommandResult{}, fmt.Errorf("receive E2B command output: %w", err)
		}
		if flags&connectFlagEndStream != 0 {
			var endStream struct {
				Error *connectError `json:"error"`
			}
			if err := json.Unmarshal(msgBytes, &endStream); err != nil {
				return CommandResult{}, fmt.Errorf("receive E2B command output: decode end stream: %w", err)
			}
			if endStream.Error != nil && (endStream.Error.Code != "" || endStream.Error.Message != "") {
				if isConnectNotFound(endStream.Error) {
					ended = true
					return CommandResult{}, fmt.Errorf("%w: %v", ErrSandboxNotFound, endStream.Error)
				}
				return CommandResult{}, fmt.Errorf("receive E2B command output: %w", endStream.Error)
			}
			break
		}
		var msg envdStartResponse
		if err := json.Unmarshal(msgBytes, &msg); err != nil {
			return CommandResult{}, fmt.Errorf("receive E2B command output: decode frame: %w", err)
		}
		event := msg.Event
		if event == nil {
			continue
		}
		if event.Start != nil {
			pid = event.Start.PID
		}
		if event.Data != nil {
			stdout.Write(event.Data.Stdout)
			stderr.Write(event.Data.Stderr)
		}
		if event.End != nil {
			ended = true
			if event.End.ExitCode != nil {
				result.ExitCode = int(*event.End.ExitCode)
			} else if event.End.ExitCodeSnake != nil {
				result.ExitCode = int(*event.End.ExitCodeSnake)
			}
			if event.End.Error != "" && result.ExitCode == 0 {
				return CommandResult{}, fmt.Errorf("E2B command failed: %s", event.End.Error)
			}
		}
	}
	if !ended {
		return CommandResult{}, errors.New("E2B command ended without an end event")
	}
	result.Stdout = stdout.String()
	result.Stderr = stderr.String()
	result.StdoutTruncated = stdout.truncated
	result.StderrTruncated = stderr.truncated
	return result, nil
}

func readConnectFrame(r io.Reader, contentEncoding string) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	flags := header[0]
	length := binary.BigEndian.Uint32(header[1:5])
	if uint64(length) > uint64(maxConnectFrameBytes) {
		return 0, nil, fmt.Errorf("connect frame size %d exceeds limit %d", length, maxConnectFrameBytes)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	if flags&connectFlagCompressed != 0 {
		if !strings.EqualFold(strings.TrimSpace(contentEncoding), "gzip") {
			return 0, nil, fmt.Errorf("unsupported connect content encoding %q", contentEncoding)
		}
		gz, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return 0, nil, fmt.Errorf("decompress connect frame: %w", err)
		}
		decompressed, err := io.ReadAll(io.LimitReader(gz, int64(maxConnectFrameBytes)+1))
		closeErr := gz.Close()
		if err != nil {
			return 0, nil, fmt.Errorf("decompress connect frame: %w", err)
		}
		if len(decompressed) > maxConnectFrameBytes {
			return 0, nil, fmt.Errorf("decompressed connect frame exceeds limit %d", maxConnectFrameBytes)
		}
		if closeErr != nil {
			return 0, nil, fmt.Errorf("decompress connect frame: %w", closeErr)
		}
		payload = decompressed
	}
	return flags, payload, nil
}

func applyConnectTimeoutHeader(ctx context.Context, header http.Header) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	ms := remaining.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	header.Set("Connect-Timeout-Ms", strconv.FormatInt(ms, 10))
}

func (c *Client) sendSignal(ctx context.Context, sandbox *Sandbox, selector envdProcessSelector, signal string) error {
	payload, err := json.Marshal(envdSendSignalRequest{
		Process: selector,
		Signal:  signal,
	})
	if err != nil {
		return err
	}
	endpoint := c.sandboxBaseURL(sandbox) + envdSendSignalProcedure
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	applyConnectTimeoutHeader(ctx, req.Header)
	c.applySandboxHeaders(req.Header, sandbox)

	resp, err := c.sandboxHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return connectResponseError(resp)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (c *Client) stopProcess(sandbox *Sandbox, pid uint32, tag string) error {
	ctx, cancel := context.WithTimeout(context.Background(), envdProcessCleanupTimeout)
	defer cancel()

	var selector envdProcessSelector
	if pid != 0 {
		selector.PID = pid
	} else {
		selector.Tag = tag
	}

	tagDeadline := time.Now().Add(envdProcessTagCleanupGrace)
	for {
		err := c.sendSignal(ctx, sandbox, selector, "SIGNAL_SIGKILL")
		if err == nil || (pid != 0 && isConnectNotFound(err)) {
			return nil
		}
		if pid != 0 || !isConnectNotFound(err) {
			return err
		}
		if !time.Now().Before(tagDeadline) {
			return nil
		}
		timer := time.NewTimer(envdProcessCleanupRetryWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func connectResponseError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var cerr connectError
	if json.Unmarshal(body, &cerr) == nil && cerr.Code != "" {
		return &cerr
	}
	message := strings.TrimSpace(string(body))
	if message == "" {
		message = resp.Status
	}
	if resp.StatusCode == http.StatusNotFound {
		return &connectError{Code: connectCodeNotFound, Message: message}
	}
	return &HTTPError{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Message:    message,
	}
}

func (c *Client) ReadFile(ctx context.Context, sandbox *Sandbox, filePath string, maxBytes int64) (File, error) {
	opened, err := c.OpenFile(ctx, sandbox, filePath)
	if err != nil {
		return File{}, err
	}
	defer opened.Body.Close()
	if maxBytes >= 0 && opened.Size > maxBytes {
		return File{Size: opened.Size}, ErrFileTooLarge
	}
	reader := io.Reader(opened.Body)
	if maxBytes >= 0 {
		reader = io.LimitReader(opened.Body, maxBytes+1)
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		return File{}, fmt.Errorf("read E2B file: %w", err)
	}
	if maxBytes >= 0 && int64(len(content)) > maxBytes {
		return File{Size: int64(len(content))}, ErrFileTooLarge
	}
	mimeType := opened.MIMEType
	if mimeType == "" {
		mimeType = http.DetectContentType(content)
	}
	return File{Content: content, MIMEType: mimeType, Size: int64(len(content))}, nil
}

func (c *Client) OpenFile(ctx context.Context, sandbox *Sandbox, filePath string) (FileReader, error) {
	if sandbox == nil || strings.TrimSpace(sandbox.ID) == "" {
		return FileReader{}, errors.New("sandbox is required")
	}
	endpoint := c.sandboxBaseURL(sandbox) + "/files?path=" + url.QueryEscape(filePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return FileReader{}, err
	}
	c.applySandboxHeaders(req.Header, sandbox)
	resp, err := c.sandboxHTTP.Do(req)
	if err != nil {
		return FileReader{}, fmt.Errorf("download E2B file: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return FileReader{}, ErrFileNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := responseError(resp)
		resp.Body.Close()
		return FileReader{}, err
	}
	mimeType := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = mime.TypeByExtension(filepath.Ext(filePath))
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return FileReader{Body: resp.Body, MIMEType: mimeType, Size: resp.ContentLength}, nil
}

var (
	ErrFileNotFound    = errors.New("file not found")
	ErrFileTooLarge    = errors.New("file exceeds limit")
	ErrSandboxNotFound = errors.New("sandbox not found")
)

func (c *Client) controlJSON(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", c.apiKey)
	req.Header.Set("User-Agent", "onlyboxes-worker-bridge-e2b")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.controlHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("E2B API request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp)
	}
	if output == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
		return fmt.Errorf("decode E2B API response: %w", err)
	}
	return nil
}

func responseError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var decoded apiError
	_ = json.Unmarshal(body, &decoded)
	message := strings.TrimSpace(decoded.Message)
	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	if message == "" {
		message = resp.Status
	}
	return &HTTPError{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Message:    message,
	}
}

func isHTTPStatus(err error, statusCode int) bool {
	var httpErr *HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == statusCode
}

func (c *Client) sandboxBaseURL(sandbox *Sandbox) string {
	if c.sandboxURL != "" {
		return c.sandboxURL
	}
	domain := strings.TrimSpace(sandbox.Domain)
	if domain == "" {
		domain = c.domain
	}
	if domain == "e2b.app" {
		return "https://sandbox.e2b.app"
	}
	return "https://" + strconv.Itoa(envdPort) + "-" + sandbox.ID + "." + domain
}

func (c *Client) applySandboxHeaders(header http.Header, sandbox *Sandbox) {
	header.Set("E2b-Sandbox-Id", sandbox.ID)
	header.Set("E2b-Sandbox-Port", strconv.Itoa(envdPort))
	header.Set("User-Agent", "onlyboxes-worker-bridge-e2b")
	if sandbox.AccessToken != "" {
		header.Set("X-Access-Token", sandbox.AccessToken)
	}
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) {
	if len(data) == 0 {
		return
	}
	if b.limit < 0 {
		_, _ = b.buf.Write(data)
		return
	}
	if b.limit == 0 {
		b.truncated = true
		return
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return
	}
	if len(data) > remaining {
		data = data[:remaining]
		b.truncated = true
	}
	_, _ = b.buf.Write(data)
}

func (b *limitedBuffer) String() string { return b.buf.String() }

package yandex

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	mrand "math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/utils"
)

const (
	boardsBase = "boards.yandex.ru"
	boardsUA   = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/153.0.0.0 Mobile Safari/537.36"
	boardsSocketHostDefault = "socket33.boards.yandex.ru"

	// Heartbeat. Сервер шлёт engine.io ping "2" (pingInterval=25000,
	// pingTimeout=30000), мы отвечаем "3". Сами шлём только heartbeat в
	// namespace dashboard каждые 20с, чтобы NAT не рвал idle-соединение;
	// клиентский "2" сервер EIO=4 считает ошибкой и закрывает сокет.
	boardsPingInterval = 15 * time.Second

	// Дедлайн чтения в основном цикле. С запасом над boardsPingInterval.
	boardsReadDeadline = 60 * time.Second

	// Таймаут ожидания 431 в handshake (с запасом под медленный мобильный LTE).
	boardsHandshakeWait = 60 * time.Second

	boardsWriteDeadline = 10 * time.Second

	boardsFastDropThreshold      = 45 * time.Second
	boardsPeriodicDropWindow     = 5 * time.Minute
	boardsPeriodicDropsForReauth = 3
)

// ---- внутренние типы ----

type boardsInfo struct {
	hash         string
	name         string
	userHash     string // payload.u из JWT
	jwt          string
	cookies      []*http.Cookie
	wsHost       string
	session      string // пустой до participant-connected/431
	dashboard    string
	currentSlide string
}

type boardsSession struct {
	Info         boardsInfo
	Conn         *websocket.Conn
	Queue        chan []byte
	writeMu      sync.Mutex
	ack          atomic.Int64
	readDeadline time.Duration
	queueMu      sync.RWMutex
	queueReady   bool

	// participant — тот, что мы отправили в subscribe. Это userHash из JWT.
	participant atomic.Pointer[string]

	// creatorHash — серверный хэш (из participant-connected/431).
	creatorHash atomic.Pointer[string]

	// selfParticipantSeen becomes true once participant-connected confirms our guest name & creatorHash.
	selfParticipantSeen atomic.Bool

	// Track server ACKs/events and peer payloads to catch zombie rooms / half-open WS early.
	lastServerActivityNano atomic.Int64
	lastPeerDataNano       atomic.Int64

	// dropQueue buffers objects to be dropped by the batched cleanup worker.
	dropQueue chan map[string]interface{}
}

func (s *boardsSession) safeWrite(msgType int, data []byte) error {
	if s == nil {
		return fmt.Errorf("boards: nil session")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.Conn == nil {
		return fmt.Errorf("boards: nil conn")
	}
	if err := s.Conn.SetWriteDeadline(time.Now().Add(boardsWriteDeadline)); err != nil {
		_ = s.Conn.Close()
		return err
	}
	if err := s.Conn.WriteMessage(msgType, data); err != nil {
		_ = s.Conn.Close()
		return err
	}
	return nil
}

func shortStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (s *boardsSession) writeEventObj(ns string, obj interface{}) error {
	_, err := s.writeEventObjID(ns, obj)
	return err
}

func (s *boardsSession) writeEventObjID(ns string, obj interface{}) (int64, error) {
	ack := s.ack.Add(1) - 1
	payload, err := json.Marshal([]interface{}{ns, obj})
	if err != nil {
		return 0, err
	}
	msg := fmt.Sprintf("42%d%s", ack, payload)
	return ack, s.safeWrite(websocket.TextMessage, []byte(msg))
}

func (s *boardsSession) writeRaw(raw string) error {
	return s.safeWrite(websocket.TextMessage, []byte(raw))
}

// ---- транспорт ----

type BoardsDropStats struct {
	Enqueued uint64
	Flushed  uint64
	Dropped  uint64
	Errors   uint64
}

type BoardsTransport struct {
	*transport.BaseTransport

	url string

	session atomic.Pointer[boardsSession]

	onDataMu sync.RWMutex
	onData   func([]byte)

	closeOnce   sync.Once
	done        chan struct{}
	nudge       chan struct{}
	forceReauth atomic.Bool

	attemptMu     sync.Mutex
	attemptCancel context.CancelFunc

	cookieJar *cookiejar.Jar
	jarMu     sync.RWMutex

	dropEnqueued atomic.Uint64
	dropFlushed  atomic.Uint64
	dropDropped  atomic.Uint64
	dropErrors   atomic.Uint64

	errNotifier func(err error, transportName, url, html, reason string)
}

func (t *BoardsTransport) DropStats() BoardsDropStats {
	return BoardsDropStats{
		Enqueued: t.dropEnqueued.Load(),
		Flushed:  t.dropFlushed.Load(),
		Dropped:  t.dropDropped.Load(),
		Errors:   t.dropErrors.Load(),
	}
}

func (t *BoardsTransport) setAttemptCancel(cancel context.CancelFunc) {
	t.attemptMu.Lock()
	if t.attemptCancel != nil {
		t.attemptCancel()
	}
	t.attemptCancel = cancel
	t.attemptMu.Unlock()
}

func (t *BoardsTransport) cancelAttempt() {
	t.attemptMu.Lock()
	if t.attemptCancel != nil {
		t.attemptCancel()
		t.attemptCancel = nil
	}
	t.attemptMu.Unlock()
}

// Reconnect closes the active WebSocket session (if any), aborts any in-flight
// auth/dial on the stale network, and wakes connectLoop immediately.
func (t *BoardsTransport) Reconnect() {
	// Quick WS redial first using cached cookies/wsHost; connectLoop falls back
	// to authorize() automatically if dial/handshake fails or dropped <45s.
	t.cancelAttempt()
	if t.nudge != nil {
		select {
		case t.nudge <- struct{}{}:
		default:
		}
	}
	if s := t.session.Load(); s != nil && s.Conn != nil {
		_ = s.Conn.Close()
	}
}

func NewBoardsTransport(rawURL string, config transport.TransportConfig) *BoardsTransport {
	jar, _ := cookiejar.New(nil)
	return &BoardsTransport{
		BaseTransport: transport.NewBaseTransport(config),
		url:           rawURL,
		done:          make(chan struct{}),
		nudge:         make(chan struct{}, 1),
		cookieJar:     jar,
	}
}

// SetErrorNotifier installs a callback for out-of-band errors. Called once
// by the manager. Boards currently never returns sentinel errors from
// fetchDocInfo (its captcha path is the old showcaptchafast, which the
// internal PoW solver handles), but the hook is wired for parity with the
// other transports.
func (t *BoardsTransport) SetErrorNotifier(fn func(err error, transportName, url, html, reason string)) {
	t.errNotifier = fn
}

func (t *BoardsTransport) Start() error {
	if err := t.BaseTransport.Start(); err != nil {
		return err
	}
	hash := extractBoardsHash(t.url)
	if hash == "" {
		return fmt.Errorf("boards: no hash in URL %q", t.url)
	}

	name := randomGuestName()
	info, err := t.authorize(hash, name)
	if err != nil {
		return fmt.Errorf("boards auth: %w", err)
	}
	utils.Debugf("[BOARDS] auth OK: hash=%s name=%q userHash=%s dashboard=%q wsHost=%s",
		info.hash, info.name, info.userHash, info.dashboard, info.wsHost)

	t.closeOnce = sync.Once{}
	t.done = make(chan struct{})
	if t.nudge == nil {
		t.nudge = make(chan struct{}, 1)
	}
	utils.SafeGo("boards.connect", func() { t.connectLoop(info) })

	return nil
}

func (t *BoardsTransport) Stop() error {
	t.cancelAttempt()
	t.closeOnce.Do(func() { close(t.done) })
	if s := t.session.Load(); s != nil {
		s.queueMu.Lock()
		s.queueReady = false
		s.queueMu.Unlock()
		if s.Conn != nil {
			_ = s.Conn.Close()
		}
	}
	t.SetConnected(false)
	return t.BaseTransport.Stop()
}

func (t *BoardsTransport) Send(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s := t.session.Load()
	if s == nil {
		return fmt.Errorf("boards: no session")
	}
	s.queueMu.RLock()
	defer s.queueMu.RUnlock()
	if !s.queueReady {
		return fmt.Errorf("boards: session not ready")
	}
	select {
	case <-t.done:
		return fmt.Errorf("boards: closed")
	default:
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	select {
	case s.Queue <- cp:
		return nil
	case <-t.done:
		return fmt.Errorf("boards: closed")
	default:
		return fmt.Errorf("boards: queue full")
	}
}

func (t *BoardsTransport) Receive(cb func([]byte)) {
	t.onDataMu.Lock()
	t.onData = cb
	t.onDataMu.Unlock()
}

func (t *BoardsTransport) IsConnected() bool {
	return t.BaseTransport.IsConnected()
}

// ---- авторизация ----
//
// 1) GET /whiteboard/?hash=<hash>   → начальные cookies
//    (может редиректнуть на showcaptchafast — тогда проходим капчу)
// 2) POST /api request-guest-token  → Set-Cookie token_<hash>=<JWT>
// 3) POST /api get-whiteboard-info  → dashboard/current_slide/ws_host

// errCaptchaRequired — sentinel error: сервер требует капчу.
var errCaptchaRequired = fmt.Errorf("captcha required")

// getAllowCaptcha делает GET и, если встречает редирект на showcaptchafast,
// возвращает errCaptchaRequired.
func (t *BoardsTransport) getAllowCaptcha(ctx context.Context, client *http.Client, u, hash string) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("User-Agent", boardsUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", "https://"+boardsBase+"/guest/?hash="+hash)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		if strings.Contains(loc, "showcaptchafast") {
			utils.Debugf("[BOARDS] redirect to captcha: %s", shortStr(loc, 100))
			return errCaptchaRequired
		}
	}
	io.Copy(io.Discard, resp.Body)
	return nil
}

func (t *BoardsTransport) authorize(hash, name string) (boardsInfo, error) {
	return t.authorizeCtx(context.Background(), hash, name)
}

func (t *BoardsTransport) authorizeCtx(ctx context.Context, hash, name string) (boardsInfo, error) {
	jar := t.jar()
	client := &http.Client{
		Jar:       jar,
		Transport: carrierTransport(),
		Timeout:   10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	docURL := "https://" + boardsBase + "/whiteboard/?hash=" + hash

	// GET whiteboard — может вернуть 302 на showcaptchafast
	if err := t.getAllowCaptcha(ctx, client, docURL, hash); err != nil {
		if err == errCaptchaRequired {
			utils.Debugf("[BOARDS] captcha required, solving...")
			if _, cerr := solveCaptcha(docURL, jar, boardsUA); cerr != nil {
				return boardsInfo{}, fmt.Errorf("captcha solve: %w", cerr)
			}
			utils.Debugf("[BOARDS] captcha solved, re-fetching whiteboard")

			// После капчи повторяем GET /whiteboard — сервер выдаёт
			// свежие cookies, нужные для последующих /api запросов.
			if err := t.getAllowCaptcha(ctx, client, docURL, hash); err != nil && err != errCaptchaRequired {
				return boardsInfo{}, fmt.Errorf("GET whiteboard (post-captcha): %w", err)
			}
		} else {
			return boardsInfo{}, err
		}
	}

	if err := t.postAPICtx(ctx, client, hash, "request-guest-token",
		map[string]string{"name": name, "hash": hash}); err != nil {
		return boardsInfo{}, fmt.Errorf("request-guest-token: %w", err)
	}

	u, _ := url.Parse("https://" + boardsBase)
	var jwt string
	for _, c := range jar.Cookies(u) {
		if c.Name == "token_"+hash {
			jwt = c.Value
		}
	}
	if jwt == "" {
		return boardsInfo{}, fmt.Errorf("token_%s not found", hash)
	}
	payload := jwtPayload(jwt)
	userHash, _ := payload["u"].(string)

	state, err := t.getWhiteboardInfoCtx(ctx, client, hash)
	if err != nil {
		return boardsInfo{}, fmt.Errorf("get-whiteboard-info: %w", err)
	}

	if state == nil {
		state = make(map[string]string)
	}
	dashboard := state["dashboard"]
	if dashboard == "" {
		dashboard = state["current_slide"]
	}
	if dashboard == "" {
		dashboard = hash
	}
	currentSlide := state["current_slide"]
	if currentSlide == "" {
		currentSlide = dashboard
	}

	var cookies []*http.Cookie
	cookies = append(cookies, jar.Cookies(u)...)

	wsHost := state["ws_host"]
	if wsHost == "" {
		wsHost = boardsSocketHostDefault
	}

	return boardsInfo{
		hash:         hash,
		name:         name,
		userHash:     userHash,
		jwt:          jwt,
		cookies:      cookies,
		wsHost:       wsHost,
		session:      "",
		dashboard:    dashboard,
		currentSlide: currentSlide,
	}, nil
}

// apiRequest builds a POST /api call: the action and its content (JSON,
// base64-encoded) in a JSON body. The API used to take a form and now
// answers 415 "Request body must use a JSON Content-Type" to one.
func apiRequest(hash, action string, content interface{}) *http.Request {
	raw, _ := json.Marshal(content)
	body, _ := json.Marshal(map[string]string{
		"action":  action,
		"content": base64.StdEncoding.EncodeToString(raw),
	})
	req, _ := http.NewRequest("POST", "https://"+boardsBase+"/api", bytes.NewReader(body))
	req.Header.Set("User-Agent", boardsUA)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	req.Header.Set("Referer", "https://"+boardsBase+"/guest/?hash="+hash)
	req.Header.Set("Origin", "https://"+boardsBase)
	return req
}

func (t *BoardsTransport) postAPI(client *http.Client, hash, action string, content interface{}) error {
	return t.postAPICtx(context.Background(), client, hash, action, content)
}

func (t *BoardsTransport) postAPICtx(ctx context.Context, client *http.Client, hash, action string, content interface{}) error {
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := client.Do(apiRequest(hash, action, content).WithContext(ctx))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		n := len(body)
		if n > 200 {
			n = 200
		}
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(body[:n]))
	}
	return nil
}

func (t *BoardsTransport) getWhiteboardInfo(client *http.Client, hash string) (map[string]string, error) {
	return t.getWhiteboardInfoCtx(context.Background(), client, hash)
}

func (t *BoardsTransport) getWhiteboardInfoCtx(ctx context.Context, client *http.Client, hash string) (map[string]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := client.Do(apiRequest(hash, "get-whiteboard-info", map[string]string{"hash": hash}).WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	var info struct {
		Error *struct {
			Code        int    `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
		Presentation struct {
			Hash       string `json:"hash"`
			Properties struct {
				CurrentSlide string `json:"current_slide"`
			} `json:"properties"`
			Items string `json:"items"`
		} `json:"presentation"`
		SocketServers []struct {
			IP string `json:"ip"`
		} `json:"socket_servers"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, err
	}
	if info.Error != nil && (info.Error.Code != 0 || info.Error.Description != "") {
		return nil, fmt.Errorf("api error %d: %s", info.Error.Code, info.Error.Description)
	}
	out := map[string]string{}
	if info.Presentation.Properties.CurrentSlide != "" {
		out["current_slide"] = info.Presentation.Properties.CurrentSlide
		out["dashboard"] = info.Presentation.Properties.CurrentSlide
	}
	if info.Presentation.Items != "" {
		if rawItems, err := base64.StdEncoding.DecodeString(info.Presentation.Items); err == nil {
			var arr []map[string]interface{}
			if json.Unmarshal(rawItems, &arr) == nil && len(arr) > 0 {
				if h, _ := arr[0]["hash"].(string); h != "" && out["dashboard"] == "" {
					out["dashboard"] = h
					out["current_slide"] = h
				}
			}
		}
	}
	if len(info.SocketServers) > 0 {
		out["ws_host"] = info.SocketServers[0].IP
	}
	if info.Presentation.Hash == "" && out["dashboard"] == "" && out["ws_host"] == "" {
		return nil, fmt.Errorf("whiteboard info missing presentation")
	}
	return out, nil
}

func jwtPayload(jwt string) map[string]interface{} {
	parts := strings.Split(jwt, ".")
	if len(parts) < 2 {
		return nil
	}
	pad := (4 - len(parts[1])%4) % 4
	b := parts[1] + strings.Repeat("=", pad)
	raw, err := base64.URLEncoding.DecodeString(b)
	if err != nil {
		return nil
	}
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)
	return m
}

func extractBoardsHash(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Query().Get("hash")
}

func randomGuestName() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("guest_%06x", time.Now().UnixNano()&0xffffff)
	}
	return "guest_" + hex.EncodeToString(b[:])
}

func randomHex(n int) string {
	buf := make([]byte, n/2)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%0*x", n, mrand.Int63())
	}
	return hex.EncodeToString(buf)
}

// ---- WS lifecycle ----

func updateBoardsReconnectPolicy(lasted time.Duration, err error, consecFail, shortDropStreak int) (nextConsecFail, nextShortDropStreak int, forceReauth, resetAttempt bool) {
	if err == nil {
		return 0, 0, false, lasted > time.Minute
	}
	nextConsecFail = consecFail + 1
	if lasted < boardsFastDropThreshold {
		forceReauth = true
	}
	if lasted < boardsPeriodicDropWindow {
		nextShortDropStreak = shortDropStreak + 1
		if nextShortDropStreak >= boardsPeriodicDropsForReauth {
			forceReauth = true
			nextShortDropStreak = 0
		}
	} else {
		nextShortDropStreak = 0
	}
	if lasted > time.Minute {
		resetAttempt = true
		nextConsecFail = 0
	}
	return nextConsecFail, nextShortDropStreak, forceReauth, resetAttempt
}

func (t *BoardsTransport) connectLoop(info boardsInfo) {
	attempt := 0
	consecFail := 0
	shortDropStreak := 0
	for {
		select {
		case <-t.done:
			return
		default:
		}
		attemptCtx, cancelAttempt := context.WithCancel(context.Background())
		t.setAttemptCancel(cancelAttempt)
		if t.forceReauth.Swap(false) || consecFail >= 1 {
			if fresh, err := t.authorizeCtx(attemptCtx, info.hash, info.name); err == nil {
				info = fresh
				consecFail = 0
				utils.Debugf("[BOARDS] re-authorized OK: wsHost=%s", info.wsHost)
			} else {
				utils.Debugf("[BOARDS] re-auth failed: %v", err)
			}
		}
		began := time.Now()
		err := t.connectAndServeCtx(attemptCtx, info)
		cancelAttempt()
		t.setAttemptCancel(nil)
		select {
		case <-t.done:
			t.SetConnected(false)
			return
		default:
		}
		lasted := time.Since(began)
		if err != nil {
			utils.Debugf("[BOARDS] ws error after %v: %v", lasted.Round(time.Second), err)
			if utils.Throttled("boards.drop", time.Minute) {
				utils.Infof("[BOARDS] connection to the board dropped after %v: %v; reconnecting", lasted.Round(time.Second), err)
			}
		}
		t.SetConnected(false)
		var reauthNeeded, resetAttempt bool
		consecFail, shortDropStreak, reauthNeeded, resetAttempt = updateBoardsReconnectPolicy(lasted, err, consecFail, shortDropStreak)
		if reauthNeeded {
			t.forceReauth.Store(true)
		}
		if resetAttempt {
			// A session that held >1m resets exponential backoff, while repeated <5m drops still trigger re-auth.
			attempt = 0
		}
		select {
		case <-t.done:
			return
		case <-t.nudge:
			attempt = 0
			continue
		case <-time.After(reconnectBackoffBoards(attempt)):
		}
		attempt++
		if attempt > 10 {
			attempt = 10
		}
	}
}

func reconnectBackoffBoards(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	shift := n - 1
	if shift > 4 {
		shift = 4
	}
	d := 500 * time.Millisecond * time.Duration(1<<uint(shift))
	if d > 6*time.Second {
		d = 6 * time.Second
	}
	d += time.Duration(mrand.Int63n(int64(d/2) + 1))
	return d
}

func (t *BoardsTransport) buildWSCookieHeader(info boardsInfo) string {
	merged := make(map[string]string)
	var order []string
	add := func(name, val string) {
		if name == "" {
			return
		}
		if _, exists := merged[name]; !exists {
			order = append(order, name)
		}
		merged[name] = val
	}
	for _, c := range info.cookies {
		add(c.Name, c.Value)
	}
	if u, err := url.Parse("https://" + boardsBase + "/"); err == nil {
		for _, c := range t.jar().Cookies(u) {
			add(c.Name, c.Value)
		}
	}
	if info.jwt != "" {
		tokName := "token_" + info.hash
		if _, ok := merged[tokName]; !ok {
			add(tokName, info.jwt)
		}
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, name+"="+merged[name])
	}
	return strings.Join(parts, "; ")
}

func (t *BoardsTransport) connectAndServe(info boardsInfo) error {
	return t.connectAndServeCtx(context.Background(), info)
}

func (t *BoardsTransport) connectAndServeCtx(ctx context.Context, info boardsInfo) error {
	if ctx == nil {
		ctx = context.Background()
	}
	wsURL := fmt.Sprintf("wss://%s/socket.io/?EIO=4&transport=websocket", info.wsHost)

	header := http.Header{}
	header.Set("User-Agent", boardsUA)
	header.Set("Origin", "https://"+boardsBase)
	header.Set("Accept-Language", "en-US,en;q=0.9")
	header.Set("Cookie", t.buildWSCookieHeader(info))

	dialer := websocket.Dialer{
		HandshakeTimeout:  15 * time.Second,
		ReadBufferSize:    64 * 1024,
		WriteBufferSize:   64 * 1024,
		EnableCompression: true,
		NetDialContext:    dialBoardsKeepAlive,
	}
	utils.Debugf("[BOARDS] dial %s", wsURL)
	dialCtx, cancelDial := context.WithCancel(ctx)
	dialFinished := make(chan struct{})
	go func() {
		select {
		case <-t.done:
			cancelDial()
		case <-dialFinished:
		}
	}()
	conn, resp, err := dialer.DialContext(dialCtx, wsURL, header)
	close(dialFinished)
	cancelDial()
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return fmt.Errorf("dial %s (http %d): %w", wsURL, status, err)
	}
	utils.Debugf("[BOARDS] WS connected: %s", info.wsHost)

	participant := info.userHash
	creator := info.userHash
	qCap := max(t.GetConfig().MaxQueueSize, 1024)
	sess := &boardsSession{
		Info:      info,
		Conn:      conn,
		Queue:     make(chan []byte, qCap),
		dropQueue: make(chan map[string]interface{}, 2048),
	}
	nowNano := time.Now().UnixNano()
	sess.lastServerActivityNano.Store(nowNano)
	sess.lastPeerDataNano.Store(nowNano)
	sess.participant.Store(&participant)
	sess.creatorHash.Store(&creator)
	t.session.Store(sess)
	sessStop := make(chan struct{})
	defer func() {
		sess.queueMu.Lock()
		sess.queueReady = false
		sess.queueMu.Unlock()
		t.session.CompareAndSwap(sess, nil)
		close(sessStop)
		_ = conn.Close()
	}()

	if err := t.handshake(sess); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}

	_ = conn.SetReadDeadline(time.Time{})

	sess.queueMu.Lock()
	select {
	case <-t.done:
		sess.queueMu.Unlock()
		return nil
	default:
	}
	sess.queueReady = true
	t.SetConnected(true)
	sess.queueMu.Unlock()
	utils.SafeGo("boards.writer", func() { t.writerLoop(sess, sessStop) })

	// No client-side engine.io ping: in EIO=4 the server pings ("2") and the
	// client answers ("3", see handleMessage). A client "2" is an invalid
	// heartbeat direction to an engine.io v4 server, which then closes the
	// socket, so the old pingLoop dropped the board every
	// boardsPingInterval. The dashboard heartbeat below keeps it busy.
	kaStop := make(chan struct{})
	utils.SafeGo("boards.keepalive", func() { t.keepAliveLoop(sess, kaStop) })
	defer close(kaStop)

	cleanupStop := make(chan struct{})
	utils.SafeGo("boards.cleaner", func() { t.cleanupLoop(sess, cleanupStop) })
	defer close(cleanupStop)

	for {
		select {
		case <-t.done:
			return nil
		default:
		}

		_ = conn.SetReadDeadline(time.Now().Add(sess.readDeadline))
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(sess.readDeadline))

		t.handleMessage(sess, msg)
	}
}

func (t *BoardsTransport) handshake(sess *boardsSession) error {
	conn := sess.Conn
	_ = conn.SetReadDeadline(time.Now().Add(boardsHandshakeWait))

	open, err := readRaw(conn)
	if err != nil {
		return fmt.Errorf("engine.io hello: %w", err)
	}
	sess.readDeadline = boardsEngineReadTimeout(open)

	if err := sess.writeRaw("40"); err != nil {
		return err
	}
	if _, err := readRaw(conn); err != nil {
		return fmt.Errorf("socket.io connect ack: %w", err)
	}

	if err := sess.writeEventObj("im", map[string]interface{}{
		"operation": "subscribe", "user": nil,
	}); err != nil {
		return err
	}

	var gotSubscribed bool
	deadline := time.Now().Add(boardsHandshakeWait)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		m, err := readRaw(conn)
		if err != nil {
			return fmt.Errorf("wait subscribed: %w", err)
		}
		t.handleMessage(sess, m)
		if bytes.Contains(m, []byte(`"subscribed"`)) {
			gotSubscribed = true
			break
		}
	}
	if !gotSubscribed {
		return fmt.Errorf("wait subscribed: timeout waiting for subscribed event")
	}

	part := *sess.participant.Load()
	utils.Debugf("[BOARDS] subscribe-slide-dashboard participant=%s", shortStr(part, 8))
	ackID, err := t.sendSubscribe(sess, part)
	if err != nil {
		return err
	}

	var gotAck bool
	deadline = time.Now().Add(boardsHandshakeWait * 2)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(boardsHandshakeWait))
		m, err := readRaw(conn)
		if err != nil {
			// gorilla/websocket caches any read/deadline error permanently, so never
			// return nil with a timed-out conn; let connectLoop dial a clean socket.
			return fmt.Errorf("wait 431: %w", err)
		}
		logBoardsHandshakePacket(sess, m, ackID)
		if isBoardsAck(m, ackID) {
			t.handle431(sess, m)
			gotAck = true
			break
		}
		if !bytes.HasPrefix(m, []byte("43")) {
			t.handleMessage(sess, m)
		}
	}
	if !gotAck {
		return fmt.Errorf("wait 431: timeout waiting for ack")
	}

	_ = conn.SetReadDeadline(time.Time{})
	utils.Debugf("[BOARDS] handshake done")
	return nil
}

// logBoardsHandshakePacket emits only protocol metadata, never payloads,
// room identifiers, cookies, participant IDs, or packet contents.
func logBoardsHandshakePacket(sess *boardsSession, m []byte, expected int64) {
	if len(m) == 0 {
		return
	}
	if m[0] == '2' {
		utils.Debugf("[BOARDS-HS] engine ping")
		return
	}
	if bytes.HasPrefix(m, []byte("43")) {
		i := 2
		for i < len(m) && m[i] >= '0' && m[i] <= '9' {
			i++
		}
		id, err := strconv.ParseInt(string(m[2:i]), 10, 64)
		if err != nil {
			utils.Debugf("[BOARDS-HS] ACK invalid id")
			return
		}
		valid := i < len(m) && json.Valid(bytes.TrimSpace(m[i:]))
		utils.Debugf("[BOARDS-HS] ACK id=%d expected=%d valid_json=%t", id, expected, valid)
		return
	}
	if bytes.HasPrefix(m, []byte("42")) {
		var items []json.RawMessage
		if err := json.Unmarshal(m[2:], &items); err != nil || len(items) < 2 {
			utils.Debugf("[BOARDS-HS] malformed event while waiting ACK")
			return
		}
		var event struct {
			Action string `json:"action"`
			Data   struct {
				Participant struct {
					Name         string `json:"name"`
					Hash         string `json:"hash"`
					Session      string `json:"session"`
					Presentation string `json:"presentation"`
				} `json:"participant"`
				Dashboard    string `json:"dashboard"`
				Presentation string `json:"presentation"`
			} `json:"data"`
		}
		if json.Unmarshal(items[1], &event) != nil {
			utils.Debugf("[BOARDS-HS] malformed event envelope")
			return
		}
		switch event.Action {
		case "participant-connected":
			p := event.Data.Participant
			utils.Debugf("[BOARDS-HS] participant event: self_name=%t participant_hash_match=%t session_match=%t presentation_match=%t dashboard_match=%t",
				p.Name != "" && p.Name == sess.Info.name,
				p.Hash != "" && sess.participant.Load() != nil && p.Hash == *sess.participant.Load(),
				p.Session != "" && sess.Info.session != "" && p.Session == sess.Info.session,
				(p.Presentation != "" && p.Presentation == sess.Info.hash) || (event.Data.Presentation != "" && event.Data.Presentation == sess.Info.hash),
				event.Data.Dashboard != "" && event.Data.Dashboard == sess.Info.dashboard)
		case "server-modify-objects", "modify-objects":
			utils.Debugf("[BOARDS-HS] object event while waiting ACK")
		default:
			utils.Debugf("[BOARDS-HS] other Socket.IO event while waiting ACK")
		}
		return
	}
	utils.Debugf("[BOARDS-HS] other packet while waiting ACK")
}

// isBoardsAck requires the actual request ID and a valid JSON array payload.
func isBoardsAck(m []byte, id int64) bool {
	prefix := "43" + strconv.FormatInt(id, 10)
	if !bytes.HasPrefix(m, []byte(prefix)) {
		return false
	}
	body := bytes.TrimSpace(m[len(prefix):])
	if len(body) == 0 || body[0] != '[' {
		return false
	}
	return json.Valid(body)
}

// Honor Engine.IO timing where available; limit untrusted values to avoid
// unbounded hangs or heartbeat storms and retain compatibility with old peers.
func boardsEngineReadTimeout(open []byte) time.Duration {
	if len(open) < 2 || open[0] != '0' {
		return boardsReadDeadline
	}
	var hello struct {
		PingInterval int64 `json:"pingInterval"`
		PingTimeout  int64 `json:"pingTimeout"`
	}
	if json.Unmarshal(open[1:], &hello) != nil || hello.PingInterval < 1000 || hello.PingInterval > 120000 || hello.PingTimeout < 1000 || hello.PingTimeout > 120000 {
		return boardsReadDeadline
	}
	return time.Duration(hello.PingInterval+hello.PingTimeout)*time.Millisecond + 10*time.Second
}

// Keep netbind and IPv4 preference: this wraps the existing dial path rather
// than creating an unbound net.Dialer and accidentally tunnelling into itself.
func dialBoardsKeepAlive(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := dialIPv4First(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
		if err := tcp.SetKeepAliveConfig(net.KeepAliveConfig{Enable: true, Idle: 10 * time.Second, Interval: 3 * time.Second, Count: 3}); err != nil {
			utils.Debugf("[BOARDS] TCP keepalive unavailable: %v", err)
		}
	} else {
		utils.Debugf("[BOARDS] TCP keepalive unavailable for wrapped connection")
	}
	return conn, nil
}

func readRaw(conn *websocket.Conn) ([]byte, error) {
	_, msg, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	return msg, nil
}

func (t *BoardsTransport) sendSubscribe(sess *boardsSession, participant string) (int64, error) {
	dash := sess.Info.dashboard
	if dash == "" {
		dash = sess.Info.hash
	}
	slide := sess.Info.currentSlide
	if slide == "" {
		slide = dash
	}
	data := map[string]interface{}{
		"session":      sess.Info.session,
		"dashboard":    dash,
		"presentation": sess.Info.hash,
		"properties": map[string]interface{}{
			"guest_mode":                     true,
			"guest_role":                     1,
			"guest_password":                 nil,
			"guest_password_expiration_date": nil,
			"current_slide":                  slide,
		},
		"participant_team_role": -1,
		"participant":           participant,
		"options": map[string]interface{}{
			"type": "landing",
			"participant": map[string]interface{}{
				"hash":         participant,
				"partner":      "yandex",
				"userHash":     sess.Info.userHash,
				"name":         sess.Info.name,
				"additional":   map[string]interface{}{"guest": true},
				"module":       "yandex",
				"presentation": sess.Info.hash,
				"identityCandidates": map[string]interface{}{
					"uidHash":    nil,
					"legacyHash": participant,
					"uid":        nil,
					"partner":    "yandex",
				},
				"module_type":            "yandex",
				"participantCaptionName": sess.Info.name,
			},
			"intermediate": "",
			"device": map[string]interface{}{
				"screen":              "674 x 619",
				"screen_width":        674,
				"screen_height":       619,
				"browser":             "Chrome",
				"browserVersion":      "153.0.0.0",
				"browserMajorVersion": 153,
				"mobile":              true,
				"os":                  "Android",
				"osVersion":           "15",
				"osMajorVersion":      15,
				"cookies":             true,
				"flashVersion":        "no check",
				"agent":               "Chrome",
				"appVersion":          boardsUA,
				"userAgent":           boardsUA,
				"appName":             "Netscape",
				"platform":            "MacIntel",
			},
		},
	}
	return sess.writeEventObjID("dashboard", map[string]interface{}{
		"action":      "subscribe-slide-dashboard",
		"data":        data,
		"participant": participant,
	})
}

// ---- отправка ----
//
// Канал — modify-objects. Создаём текстовый объект с payload в value.
// Сервер broadcast'ит как server-modify-objects, который обрабатывается
// в handleServerModifyObjects.

func (t *BoardsTransport) writerLoop(sess *boardsSession, stop <-chan struct{}) {
	queue := sess.Queue
	for {
		select {
		case <-stop:
			return
		case <-t.done:
			return
		case pkt := <-queue:
			if err := t.sendNotifyPosition(sess, pkt); err != nil {
				utils.Debugf("[BOARDS] notify-position: %v", err)
				_ = sess.Conn.Close()
				return
			} else {
				t.RecordSend(len(pkt))
			}
		}
	}
}

// sendNotifyPosition отправляет modify-objects с текстовым объектом.
// Payload передаём в _attributes_.value как base64. Сервер broadcast'ит
// это как server-modify-objects, который peer'ы обрабатывают.
func (t *BoardsTransport) sendNotifyPosition(sess *boardsSession, pkt []byte) error {
	// Уникальный ID объекта и случайные координаты.
	obj := buildModifyObjects(base64.StdEncoding.EncodeToString(pkt), randomHex(32),
		mrand.Intn(2000), mrand.Intn(1200), *sess.creatorHash.Load(), *sess.participant.Load())
	return sess.writeEventObj("dashboard", obj)
}

// buildModifyObjects is the modify-objects event carrying one packet as a
// text object whose value is the base64 payload. Pure, and exported through
// BoardsModifyObjects so the JS port can be compared with it byte for byte.
func buildModifyObjects(b64, objID string, x, y int, creator, participant string) map[string]interface{} {
	return map[string]interface{}{
		"action": "modify-objects",
		"data": map[string]interface{}{
			"objects": []map[string]interface{}{
				{
					"_attributes_": map[string]interface{}{
						"id":          objID,
						"value":       b64, // payload как base64
						"style":       "text;html=1;strokeColor=none;fillColor=none;align=left;verticalAlign=middle;whiteSpace=wrap;rounded=0;fontSize=1;",
						"vertex":      "1",
						"type":        "textbox",
						"creatorHash": creator,
						"parent":      "DASHBOARD",
						"index":       "1",
					},
					"mxGeometry": []map[string]interface{}{
						{
							"_attributes_": map[string]interface{}{
								"x":      fmt.Sprintf("%d", x),
								"y":      fmt.Sprintf("%d", y),
								"width":  "1",
								"height": "1",
								"as":     "geometry",
							},
						},
					},
					"hash": objID,
				},
			},
			"valueChanges": map[string]bool{
				objID: true,
			},
		},
		"participant": participant,
	}
}

// BoardsModifyObjects is the JSON of the dashboard event buildModifyObjects
// makes: ["dashboard", {...}], as it goes on the wire after the "42<ack>"
// prefix.
func BoardsModifyObjects(b64, objID string, x, y int, creator, participant string) []byte {
	body, _ := json.Marshal([]interface{}{"dashboard", buildModifyObjects(b64, objID, x, y, creator, participant)})
	return body
}

// dropObjects отправляет drop-objects для удаления объектов с доски.
func (t *BoardsTransport) dropObjects(sess *boardsSession, objects []map[string]interface{}) {
	if len(objects) == 0 {
		return
	}
	obj := map[string]interface{}{
		"action": "drop-objects",
		"data": map[string]interface{}{
			"objects": objects,
		},
		"participant": *sess.participant.Load(),
	}
	if err := sess.writeEventObj("dashboard", obj); err != nil {
		t.dropErrors.Add(1)
		utils.Debugf("[BOARDS] drop-objects: %v", err)
	} else {
		t.dropFlushed.Add(uint64(len(objects)))
		utils.Debugf("[BOARDS] dropped %d objects", len(objects))
	}
}

func (t *BoardsTransport) cleanupLoop(sess *boardsSession, stop chan struct{}) {
	tick := time.NewTicker(1000 * time.Millisecond)
	defer tick.Stop()

	const maxBatch = 64
	batch := make([]map[string]interface{}, 0, maxBatch)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		t.dropObjects(sess, batch)
		batch = make([]map[string]interface{}, 0, maxBatch)
	}

	for {
		select {
		case <-stop:
			flush()
			return
		case <-t.done:
			return
		case obj := <-sess.dropQueue:
			batch = append(batch, obj)
			if len(batch) >= maxBatch {
				flush()
			}
		case <-tick.C:
			flush()
		}
	}
}

// ---- keepalive ----

func (t *BoardsTransport) keepAliveLoop(sess *boardsSession, stop chan struct{}) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	lastSent := time.Now()
	var awaitingAckSince time.Time
	for {
		select {
		case <-stop:
			return
		case <-t.done:
			return
		case <-tick.C:
			now := time.Now()
			// Watchdog 1: server ACK/event timeout after heartbeat -> half-open WS.
			if !awaitingAckSince.IsZero() {
				if sess.lastServerActivityNano.Load() >= awaitingAckSince.UnixNano() {
					awaitingAckSince = time.Time{}
				} else if now.Sub(awaitingAckSince) >= 10*time.Second {
					utils.Infof("[BOARDS] heartbeat ack timeout (>10s); closing stale websocket")
					_ = sess.Conn.Close()
					return
				}
			}
			// Watchdog 2: completely idle room >12m -> refresh session to avoid silent room eviction.
			if lastPeer := sess.lastPeerDataNano.Load(); lastPeer > 0 && now.Sub(time.Unix(0, lastPeer)) >= 12*time.Minute {
				utils.Debugf("[BOARDS] idle room >12m; refreshing websocket session")
				t.forceReauth.Store(true)
				_ = sess.Conn.Close()
				return
			}
			if now.Sub(lastSent) < boardsPingInterval {
				continue
			}
			obj := map[string]interface{}{
				"action":      "heartbeat",
				"data":        map[string]interface{}{},
				"participant": *sess.participant.Load(),
			}
			awaitingAckSince = now
			lastSent = now
			if err := sess.writeEventObj("dashboard", obj); err != nil {
				utils.Debugf("[BOARDS] heartbeat: %v", err)
				return
			}
		}
	}
}

// ---- приём ----

func (t *BoardsTransport) handleMessage(sess *boardsSession, raw []byte) {
	if len(raw) == 1 && raw[0] == '2' {
		utils.Debugf("[BOARDS] ping -> pong")
		_ = sess.writeRaw("3")
		return
	}
	if len(raw) == 1 && raw[0] == '3' {
		return
	}

	if bytes.HasPrefix(raw, []byte("43")) {
		sess.lastServerActivityNano.Store(time.Now().UnixNano())
		return
	}
	if !bytes.HasPrefix(raw, []byte("42[")) {
		return
	}
	sess.lastServerActivityNano.Store(time.Now().UnixNano())
	idx := bytes.IndexByte(raw, '[')
	if idx < 0 {
		return
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw[idx:], &arr); err != nil {
		return
	}
	if len(arr) < 2 {
		return
	}

	var envelope struct {
		Action      string          `json:"action"`
		Data        json.RawMessage `json:"data"`
		Participant string          `json:"participant"`
	}
	if err := json.Unmarshal(arr[1], &envelope); err != nil {
		return
	}

	switch envelope.Action {
	case "participant-connected":
		t.handleParticipantConnected(sess, envelope.Data)
	case "server-modify-objects", "modify-objects":
		t.handleServerModifyObjects(sess, envelope.Data, envelope.Action)
	}
}

func (t *BoardsTransport) handleParticipantConnected(sess *boardsSession, raw json.RawMessage) {
	var d struct {
		Participant struct {
			Hash    string `json:"hash"`
			Session string `json:"session"`
			Name    string `json:"name"`
		} `json:"participant"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return
	}
	utils.Debugf("[BOARDS] participant-connected: name=%q hash=%s session=%s",
		d.Participant.Name, shortStr(d.Participant.Hash, 8), shortStr(d.Participant.Session, 8))

	if d.Participant.Session != "" && sess.Info.session == "" {
		sess.Info.session = d.Participant.Session
	}

	if d.Participant.Name == sess.Info.name && d.Participant.Hash != "" {
		h := d.Participant.Hash
		sess.creatorHash.Store(&h)
		sess.selfParticipantSeen.Store(true)
		utils.Debugf("[BOARDS] creatorHash from participant-connected: %s", shortStr(h, 8))
	}
}

func (t *BoardsTransport) handleServerModifyObjects(sess *boardsSession, raw json.RawMessage, action string) {
	payloads, toDelete := ModifyObjectsPayloads(raw, *sess.participant.Load(), sess.Info.userHash, sess.Info.name)
	if len(payloads) > 0 {
		sess.lastPeerDataNano.Store(time.Now().UnixNano())
	}

	for _, decoded := range payloads {
		utils.Debugf("[BOARDS<-] %s pktlen=%d", action, len(decoded))
		t.RecordReceive(len(decoded))
		t.onDataMu.RLock()
		cb := t.onData
		t.onDataMu.RUnlock()
		if cb != nil {
			cb(decoded)
		}
	}

	// Удаляем принятые объекты (bounded queue: при переполнении вытесняем старейший элемент и считаем потери)
	if len(toDelete) > 0 && sess.dropQueue != nil {
		for _, obj := range toDelete {
			select {
			case sess.dropQueue <- obj:
				t.dropEnqueued.Add(1)
			default:
				// Evict oldest queued item so memory stays strictly bounded while newest objects are cleaned.
				select {
				case <-sess.dropQueue:
				default:
				}
				select {
				case sess.dropQueue <- obj:
					t.dropEnqueued.Add(1)
				default:
				}
				t.dropDropped.Add(1)
				if utils.Throttled("boards.dropQueueFull", 5*time.Second) {
					utils.Debugf("[BOARDS] dropQueue full (cap=%d), evicted oldest cleanup item (dropped=%d)",
						cap(sess.dropQueue), t.dropDropped.Load())
				}
			}
		}
	}
}

// ModifyObjectsPayloads reads a (server-)modify-objects event: the packets
// carried by objects that are not our own echo (decoded, in order), and the
// drop-objects entries that delete exactly those objects from the board.
// Pure, and exported so the JS port can be compared with it.
func ModifyObjectsPayloads(raw json.RawMessage, myPart, myUser, myName string) (payloads [][]byte, toDelete []map[string]interface{}) {
	var d struct {
		Dashboard string `json:"dashboard"`
		Name      string `json:"name"`
		Session   string `json:"session"`
		Objects   []struct {
			Attributes map[string]interface{}   `json:"_attributes_"`
			Hash       string                   `json:"hash"`
			Geometry   []map[string]interface{} `json:"mxGeometry"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, nil
	}
	for _, o := range d.Objects {
		val, _ := o.Attributes["value"].(string)
		if val == "" {
			continue
		}
		creator, _ := o.Attributes["creatorHash"].(string)

		if creator != "" && (creator == myPart || creator == myUser) {
			continue // own echo
		}
		if d.Name != "" && d.Name == myName {
			continue // own echo
		}

		decoded, err := base64.StdEncoding.DecodeString(val)
		if err != nil || len(decoded) == 0 {
			continue
		}
		payloads = append(payloads, decoded)

		// Собираем объект для удаления
		toDelete = append(toDelete, map[string]interface{}{
			"_attributes_": o.Attributes,
			"mxGeometry":   o.Geometry,
			"hash":         o.Hash,
		})
	}
	return payloads, toDelete
}

func (t *BoardsTransport) handle431(sess *boardsSession, raw []byte) {
	idxArr := bytes.IndexByte(raw, '[')
	idxObj := bytes.IndexByte(raw, '{')

	var targetJSON []byte
	if idxArr >= 0 && (idxObj < 0 || idxArr < idxObj) {
		body := raw[idxArr:]
		var arr []json.RawMessage
		if err := json.Unmarshal(body, &arr); err != nil || len(arr) == 0 {
			return
		}
		targetJSON = arr[0]
	} else if idxObj >= 0 {
		targetJSON = raw[idxObj:]
	} else {
		return
	}

	if !bytes.Contains(targetJSON, []byte(`"dashboard_link"`)) &&
		!bytes.Contains(targetJSON, []byte(`"participantHash"`)) &&
		!bytes.Contains(targetJSON, []byte(`"creatorHash"`)) &&
		!bytes.Contains(targetJSON, []byte(`"session"`)) &&
		!bytes.Contains(targetJSON, []byte(`"dashboard"`)) {
		return
	}

	type participantFields struct {
		Hash            string `json:"hash"`
		Session         string `json:"session"`
		ParticipantHash string `json:"participantHash"`
		CreatorHash     string `json:"creatorHash"`
		DashboardLink   struct {
			Session   string `json:"session"`
			Dashboard string `json:"dashboard"`
		} `json:"dashboard_link"`
	}
	var snap struct {
		Participant participantFields `json:"participant"`
		participantFields
	}
	if err := json.Unmarshal(targetJSON, &snap); err != nil {
		return
	}

	session := snap.Participant.Session
	if session == "" {
		session = snap.Participant.DashboardLink.Session
	}
	if session == "" {
		session = snap.participantFields.Session
	}
	if session == "" {
		session = snap.participantFields.DashboardLink.Session
	}
	if session != "" && sess.Info.session == "" {
		sess.Info.session = session
		utils.Debugf("[BOARDS] session from 431: %s", shortStr(session, 8))
	}

	dashboard := snap.Participant.DashboardLink.Dashboard
	if dashboard == "" {
		dashboard = snap.participantFields.DashboardLink.Dashboard
	}
	if dashboard != "" {
		sess.Info.dashboard = dashboard
		sess.Info.currentSlide = dashboard
		utils.Debugf("[BOARDS] dashboard from 431: %s", shortStr(dashboard, 8))
	}

	creator := snap.Participant.CreatorHash
	if creator == "" {
		creator = snap.Participant.ParticipantHash
	}
	if creator == "" {
		creator = snap.participantFields.CreatorHash
	}
	if creator == "" {
		creator = snap.participantFields.ParticipantHash
	}
	if creator != "" {
		sess.creatorHash.Store(&creator)
		utils.Debugf("[BOARDS] creatorHash from 431: %s", shortStr(creator, 8))
	}
}

// jar returns the transport's shared cookie jar (never nil).
func (t *BoardsTransport) jar() *cookiejar.Jar {
	t.jarMu.RLock()
	jar := t.cookieJar
	t.jarMu.RUnlock()
	if jar == nil {
		jar, _ = cookiejar.New(nil)
		t.jarMu.Lock()
		t.cookieJar = jar
		t.jarMu.Unlock()
	}
	return jar
}

// ---- CookieExchanger ----

// FetchCookies returns a snapshot of the transport's current cookie jar as
// name -> value for boards.yandex.ru.
func (t *BoardsTransport) FetchCookies() (map[string]string, error) {
	u, err := url.Parse("https://" + boardsBase + "/")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	for _, c := range t.jar().Cookies(u) {
		out[c.Name] = c.Value
	}
	return out, nil
}

// ApplyCookies replaces the transport's cookie jar and forces the current WS
// session to reconnect.
func (t *BoardsTransport) ApplyCookies(values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	u, _ := url.Parse("https://" + boardsBase + "/")
	jar, _ := cookiejar.New(nil)
	cookies := make([]*http.Cookie, 0, len(values))
	for k, v := range values {
		cookies = append(cookies, &http.Cookie{Name: k, Value: v, Path: "/"})
	}
	jar.SetCookies(u, cookies)

	t.jarMu.Lock()
	t.cookieJar = jar
	t.jarMu.Unlock()

	utils.Debugf("[BOARDS] applied %d cookies, forcing reconnect", len(cookies))

	if s := t.session.Load(); s != nil && s.Conn != nil {
		_ = s.Conn.Close()
	}
	return nil
}

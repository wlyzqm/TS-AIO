package panel

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	ts "github.com/honeybbq/teamspeak-go"
)

func filePath(raw string) (string, error) {
	if raw == "" || len(raw) > 4096 || !strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "\\:") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", bad("文件路径无效")
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", bad("不能访问频道目录以外的路径")
		}
	}
	return path.Clean(raw), nil
}
func (a *App) fileAccess(r *http.Request, p Principal, capability, channel string) (Server, int64, error) {
	cid, e := strconv.ParseInt(channel, 10, 64)
	if e != nil || cid < 0 {
		return Server{}, 0, bad("请选择频道")
	}
	if !allowed(p.Grants, capability, r.PathValue("id"), cid) {
		return Server{}, 0, fail(403, "没有此频道的文件权限")
	}
	server, e := a.Store.Server(r.Context(), r.PathValue("id"))
	return server, cid, e
}
func fileQueryError(e error) error {
	var qe *QueryError
	if errors.As(e, &qe) {
		return fail(422, e.Error())
	}
	return fail(502, "文件服务请求失败，请检查 TeamSpeak 连接")
}

func fileTransferStatus(info map[string]string) error {
	if code := info["status"]; code != "" && code != "0" {
		if strings.Contains(info["msg"], "already exists") {
			return fail(409, "同名文件已存在，请重命名后再上传")
		}
		return fail(422, "TeamSpeak 文件传输失败（"+code+"）："+info["msg"])
	}
	return nil
}

// Native ftrenamefile replaces an existing destination. Check the destination
// directory explicitly before issuing it; this is not a cross-client CAS.
func (a *App) checkFileDestination(ctx context.Context, server Server, params map[string]string) error {
	cid, password := params["tcid"], params["tcpw"]
	if cid == "" {
		cid, password = params["cid"], params["cpw"]
	}
	rows, e := a.Query.Do(ctx, server, "ftgetfilelist", map[string]string{"cid": cid, "cpw": password, "path": path.Dir(params["newname"])}, nil)
	if e != nil {
		return fileQueryError(e)
	}
	for _, row := range rows {
		if cid == params["cid"] && path.Dir(params["oldname"]) == path.Dir(params["newname"]) && row["name"] == path.Base(params["oldname"]) {
			continue
		}
		if strings.EqualFold(row["name"], path.Base(params["newname"])) {
			return fail(409, "目标目录中已有同名文件，请使用其他名称")
		}
	}
	return nil
}

func (a *App) registerFiles() {
	// These small IDs remain reserved until the corresponding TCP transfer exits.
	// ponytail: four transfers bound memory/socket use; raise after host measurements.
	a.fileSlots = make(chan uint16, 4)
	for id := uint16(1); id <= 4; id++ {
		a.fileSlots <- id
	}
	a.route("POST /api/servers/{id}/files/upload", "", a.uploadFile)
	// Native form downloads stream into the browser download manager, avoiding a
	// whole-file Blob. The CSRF token is in the bounded POST body, never in a URL.
	a.Mux.HandleFunc("POST /api/servers/{id}/files/download", func(w http.ResponseWriter, r *http.Request) {
		p, e := a.principal(r)
		if e == nil {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			if r.ParseForm() != nil {
				e = bad("下载请求格式无效")
			} else if !a.sameOrigin(r) || r.PostForm.Get("csrf") != p.CSRF {
				e = fail(403, "下载请求校验失败，请回到控制台重试")
			}
		}
		if e == nil {
			e = a.downloadFile(w, r, p)
		}
		a.respond(w, r, e)
	})
}
func (a *App) fileSlot() (uint16, func(), error) {
	select {
	case id := <-a.fileSlots:
		return id, func() { a.fileSlots <- id }, nil
	default:
		return 0, nil, fail(429, "正在传输的文件较多，请稍后重试")
	}
}
func (a *App) stopFileTransfer(server Server, id string, remove bool) {
	if id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	value := "0"
	if remove {
		value = "1"
	}
	_, _ = a.Query.Do(ctx, server, "ftstop", map[string]string{"serverftfid": id, "delete": value}, nil)
}
func fileConnection(ctx context.Context, server Server, info map[string]string) (net.Conn, error) {
	port, e := strconv.ParseUint(info["port"], 10, 16)
	if e != nil || port == 0 {
		return nil, fail(502, "TeamSpeak 返回了无效文件端口")
	}
	key := info["ftkey"]
	if len(key) != 32 || strings.IndexFunc(key, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '/')
	}) >= 0 {
		return nil, fail(502, "TeamSpeak 返回了无效文件凭据")
	}
	// Connect only to the administrator-configured Query host. Do not let an
	// advertised transfer IP redirect authenticated users into unrelated services.
	host, _, e := net.SplitHostPort(server.QueryAddress)
	if e != nil {
		return nil, e
	}
	conn, e := ts.DialFileTransferContext(ctx, host, uint16(port), key)
	if e != nil {
		return nil, fail(502, "无法连接 TeamSpeak 文件端口，请确认 Query 主机的文件端口可达")
	}
	return conn, nil
}

func (a *App) transferContext(w http.ResponseWriter, r *http.Request, conn net.Conn, server Server, cid int64, capability string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(r.Context())
	done := make(chan struct{})
	control := http.NewResponseController(w)
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p, e := a.principal(r)
				if e == nil && !allowed(p.Grants, capability, server.ID, cid) {
					e = fail(403, "频道文件权限已撤销")
				}
				if e == nil {
					var current Server
					current, e = a.Store.Server(ctx, server.ID)
					if e == nil && (current.QueryAddress != server.QueryAddress || current.ServerID != server.ServerID) {
						e = fail(409, "服务器连接已改变，请重试")
					}
				}
				if e != nil {
					cancel(e)
					return
				}
			}
		}
	}()
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(interrupted)
		_ = conn.Close()
		_ = control.SetReadDeadline(time.Now())
		_ = control.SetWriteDeadline(time.Now())
	})
	return ctx, func() {
		stopped := stop()
		cancel(nil)
		<-done
		if !stopped {
			<-interrupted
		}
		_ = conn.Close()
		_ = control.SetReadDeadline(time.Time{})
		_ = control.SetWriteDeadline(time.Time{})
	}
}
func copyFileStream(ctx context.Context, w http.ResponseWriter, conn net.Conn, dst io.Writer, src io.Reader, size int64) error {
	control := http.NewResponseController(w)
	buffer := make([]byte, 32<<10)
	for remaining := size; remaining > 0; {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		deadline := time.Now().Add(30 * time.Second)
		_ = conn.SetDeadline(deadline)
		_ = control.SetReadDeadline(deadline)
		_ = control.SetWriteDeadline(deadline)
		n := int64(len(buffer))
		if n > remaining {
			n = remaining
		}
		read, e := io.ReadFull(src, buffer[:n])
		if e != nil {
			return e
		}
		written, e := dst.Write(buffer[:read])
		if e != nil {
			return e
		}
		if written != read {
			return io.ErrShortWrite
		}
		remaining -= int64(read)
	}
	return nil
}
func (a *App) uploadFile(w http.ResponseWriter, r *http.Request, p Principal) error {
	server, cid, e := a.fileAccess(r, p, "files.manage", r.URL.Query().Get("cid"))
	if e != nil {
		return e
	}
	name, e := filePath(r.URL.Query().Get("name"))
	if e != nil {
		return e
	}
	if name == "/" {
		return bad("请选择文件名")
	}
	if r.ContentLength < 0 {
		return fail(411, "上传需要提供文件长度")
	}
	id, release, e := a.fileSlot()
	if e != nil {
		return e
	}
	defer release()
	password, e := url.PathUnescape(r.Header.Get("X-Channel-Password"))
	if e != nil {
		return bad("频道密码格式无效")
	}
	params := map[string]string{"clientftfid": strconv.Itoa(int(id)), "cid": strconv.FormatInt(cid, 10), "cpw": password, "name": name, "size": strconv.FormatInt(r.ContentLength, 10), "overwrite": "0", "resume": "0", "proto": "0"}
	rows, e := a.Query.Do(r.Context(), server, "ftinitupload", params, nil)
	if e != nil {
		return fileQueryError(e)
	}
	if len(rows) != 1 {
		return fail(502, "文件上传未获得传输凭据")
	}
	info := rows[0]
	if e = fileTransferStatus(info); e != nil {
		return e
	}
	completed := false
	defer func() {
		if !completed {
			a.stopFileTransfer(server, info["serverftfid"], true)
		}
	}()
	if info["seekpos"] != "0" {
		return fail(502, "服务器返回了意外的续传位置")
	}
	conn, e := fileConnection(r.Context(), server, info)
	if e != nil {
		return e
	}
	ctx, finish := a.transferContext(w, r, conn, server, cid, "files.manage")
	defer finish()
	if e = copyFileStream(ctx, w, conn, conn, r.Body, r.ContentLength); e != nil {
		return fail(502, "上传中断；请刷新文件列表检查是否存在未完成文件")
	}
	// A successful write only reaches the OS socket buffer. Wait for the TS
	// endpoint to finish, then confirm its stored length before reporting success.
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	var ack [1]byte
	if n, e := conn.Read(ack[:]); n != 0 || e != io.EOF {
		return fail(502, "未收到 TeamSpeak 文件传输完成通知，请检查文件列表")
	}
	rows, e = a.Query.Do(ctx, server, "ftgetfileinfo", map[string]string{"cid": params["cid"], "cpw": password, "name": name}, nil)
	if e != nil {
		return fileQueryError(e)
	}
	if len(rows) != 1 || rows[0]["size"] != params["size"] {
		return fail(502, "服务器文件长度与上传内容不一致")
	}
	completed = true
	writeJSON(w, map[string]any{"name": name, "size": r.ContentLength})
	return nil
}
func (a *App) downloadFile(w http.ResponseWriter, r *http.Request, p Principal) error {
	server, cid, e := a.fileAccess(r, p, "files.read", r.PostForm.Get("cid"))
	if e != nil {
		return e
	}
	name, e := filePath(r.PostForm.Get("name"))
	if e != nil {
		return e
	}
	if name == "/" {
		return bad("请选择文件")
	}
	id, release, e := a.fileSlot()
	if e != nil {
		return e
	}
	defer release()
	rows, e := a.Query.Do(r.Context(), server, "ftinitdownload", map[string]string{"clientftfid": strconv.Itoa(int(id)), "cid": strconv.FormatInt(cid, 10), "cpw": r.PostForm.Get("password"), "name": name, "seekpos": "0", "proto": "0"}, nil)
	if e != nil {
		return fileQueryError(e)
	}
	if len(rows) != 1 {
		return fail(502, "文件下载未获得传输凭据")
	}
	info := rows[0]
	if e = fileTransferStatus(info); e != nil {
		return e
	}
	defer a.stopFileTransfer(server, info["serverftfid"], false)
	size, e := strconv.ParseInt(info["size"], 10, 64)
	if e != nil || size < 0 {
		return fail(502, "服务器返回的文件长度无效")
	}
	conn, e := fileConnection(r.Context(), server, info)
	if e != nil {
		return e
	}
	ctx, finish := a.transferContext(w, r, conn, server, cid, "files.read")
	defer finish()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	if e = copyFileStream(ctx, w, conn, w, conn, size); e != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}

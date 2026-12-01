package panel

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"
)

func (a *App) registerTSLogin() {
	a.Mux.HandleFunc("POST /api/auth/teamspeak/start", func(w http.ResponseWriter, r *http.Request) { a.respond(w, r, a.startTSLogin(w, r)) })
	a.Mux.HandleFunc("POST /api/auth/teamspeak/verify", func(w http.ResponseWriter, r *http.Request) { a.respond(w, r, a.verifyTSLogin(w, r)) })
}
func (a *App) tsLoginCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "tsaio_ts_flow", Value: value, Path: "/api/auth/teamspeak/", HttpOnly: true, Secure: a.Config.TLSCert != "" || strings.HasPrefix(a.Config.PublicURL, "https://"), SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}
func (a *App) startTSLogin(w http.ResponseWriter, r *http.Request) error {
	if !a.sameOrigin(r) {
		return fail(403, "登录来源不匹配")
	}
	if err := a.limitLogin(r); err != nil {
		return err
	}
	var input struct {
		ServerID string `json:"server_id"`
		UID      string `json:"uid"`
	}
	if err := decode(w, r, &input); err != nil {
		return err
	}
	if input.UID == "" || len(input.UID) > 128 {
		return bad("请填写 TeamSpeak 身份唯一 ID")
	}
	var enabled int
	if err := a.Store.DB.QueryRowContext(r.Context(), "SELECT 1 FROM ts_login_servers WHERE server_id=?", input.ServerID).Scan(&enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fail(404, "此服务器未启用身份登录")
		}
		return err
	}
	// The per-identity cooldown also limits messages from different source IPs.
	var last int64
	err := a.Store.DB.QueryRowContext(r.Context(), "SELECT COALESCE(MAX(expires),0) FROM ts_login_challenges WHERE server_id=? AND uid=?", input.ServerID, input.UID).Scan(&last)
	if err != nil {
		return err
	}
	if last > time.Now().Add(4*time.Minute).Unix() {
		return fail(429, "验证码刚刚发送，请稍后再试")
	}
	server, err := a.Store.Server(r.Context(), input.ServerID)
	if err != nil {
		return err
	}
	clients, err := a.Query.Do(r.Context(), server, "clientlist", nil, []string{"-uid"})
	if err != nil {
		return fail(502, "暂时无法验证 TS 在线身份，请联系管理员检查 Query 连接")
	}
	var nickname, clid string
	for _, client := range clients {
		if client["client_unique_identifier"] == input.UID && client["client_type"] == "0" {
			if clid != "" {
				return bad("该身份有多个在线连接，请仅保留一个连接再试")
			}
			clid = client["clid"]
			nickname = client["client_nickname"]
		}
	}
	if clid == "" {
		return bad("未找到此在线身份，请先连接到所选 TeamSpeak 服务器")
	}
	info, lease, err := a.Query.Identity(r.Context(), server, clid)
	if err != nil {
		return fail(502, "无法跟踪在线身份，请联系管理员检查 Query 事件订阅权限")
	}
	if info["client_unique_identifier"] != input.UID {
		return fail(409, "在线身份已变化，请重新开始")
	}
	n, err := rand.Int(rand.Reader, big.NewInt(100000000))
	if err != nil {
		return err
	}
	code := fmt.Sprintf("%08d", n.Int64())
	id, cookie := rand.Text()+rand.Text(), rand.Text()+rand.Text()
	_, err = a.Store.DB.ExecContext(r.Context(), "DELETE FROM ts_login_challenges WHERE expires<?", time.Now().Unix())
	if err != nil {
		return err
	}
	result, err := a.Store.DB.ExecContext(r.Context(), "INSERT INTO ts_login_challenges(id,cookie_hash,server_id,uid,nickname,client_id,connection_proof,code_hash,expires) SELECT ?,?,?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM ts_login_challenges WHERE server_id=? AND uid=? AND expires>?)", id, tokenHash(cookie), input.ServerID, input.UID, nickname, clid, lease.proof(), tokenHash(id+code), time.Now().Add(5*time.Minute).Unix(), input.ServerID, input.UID, time.Now().Add(4*time.Minute).Unix())
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fail(429, "验证码刚刚发送，请稍后再试")
	}
	_, err = a.Query.Do(r.Context(), server, "sendtextmessage", map[string]string{"targetmode": "1", "target": clid, "msg": "TS-AIO 登录验证码：" + code + "，5 分钟内有效。请在发起登录的浏览器中填写。若非本人操作，请忽略，勿转发验证码。"}, nil)
	if err != nil {
		_, _ = a.Store.DB.ExecContext(r.Context(), "DELETE FROM ts_login_challenges WHERE id=?", id)
		return fail(502, "验证码发送未确认，请稍后重新发起登录")
	}
	a.tsLoginCookie(w, cookie, 300)
	writeJSON(w, map[string]string{"challenge_id": id, "message": "验证码已发送到 TeamSpeak 私聊"})
	return nil
}
func (a *App) verifyTSLogin(w http.ResponseWriter, r *http.Request) error {
	if !a.sameOrigin(r) {
		return fail(403, "登录来源不匹配")
	}
	if err := a.limitLogin(r); err != nil {
		return err
	}
	var input struct {
		ID   string `json:"challenge_id"`
		Code string `json:"code"`
	}
	if err := decode(w, r, &input); err != nil {
		return err
	}
	if len(input.Code) != 8 || len(input.ID) > 128 {
		return bad("请填写 8 位验证码")
	}
	cookie, err := r.Cookie("tsaio_ts_flow")
	if err != nil {
		return fail(401, "验证已过期，请重新发送验证码")
	}
	tx, err := a.Store.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var server, uid, nickname, hash, clid, proof string
	err = tx.QueryRow("UPDATE ts_login_challenges SET attempts=attempts+1 WHERE id=? AND cookie_hash=? AND expires>? AND attempts<5 AND EXISTS(SELECT 1 FROM ts_login_servers l WHERE l.server_id=ts_login_challenges.server_id) RETURNING server_id,uid,nickname,code_hash,client_id,connection_proof", input.ID, tokenHash(cookie.Value), time.Now().Unix()).Scan(&server, &uid, &nickname, &hash, &clid, &proof)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(401, "验证已过期或尝试次数过多，请重新发送验证码")
	}
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(tokenHash(input.ID+input.Code))) != 1 {
		if err = tx.Commit(); err != nil {
			return err
		}
		return fail(401, "验证码不正确")
	}
	if _, err = tx.Exec("DELETE FROM ts_login_challenges WHERE id=?", input.ID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	configured, err := a.Store.Server(r.Context(), server)
	if err != nil {
		return err
	}
	info, lease, err := a.Query.Identity(r.Context(), configured, clid)
	if err != nil || lease.proof() != proof || info["client_unique_identifier"] != uid {
		return fail(401, "TS 连接已变化，请保持在线并重新发送验证码")
	}
	a.tsLoginCookie(w, "", -1)
	u, err := a.externalUser(r.Context(), "teamspeak", server, uid, nickname)
	if err != nil {
		return err
	}
	p, err := a.newSession(w, r, u)
	if err != nil {
		return err
	}
	writeJSON(w, p)
	return nil
}

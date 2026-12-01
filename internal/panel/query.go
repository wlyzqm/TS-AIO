package panel

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/honeybbq/teamspeak-go/commands"
)

type QueryPool struct {
	mu      sync.Mutex
	clients map[string]*queryClient
}
type QueryLease struct {
	ClientID   string
	Connection string
	Departures uint64
}

func (l QueryLease) proof() string { return l.Connection + ":" + strconv.FormatUint(l.Departures, 10) }

type queryClient struct {
	loginError   error
	blockedUntil time.Time
	connectionID string
	departures   map[string]uint64
	watching     bool
	lastUsed     time.Time
	mu           sync.Mutex
	config       Server
	conn         net.Conn
	scanner      *bufio.Scanner
}
type QueryError struct {
	Code    int
	Message string
	Extra   string
}

func (e *QueryError) Error() string {
	if e.Code == 520 {
		return "TeamSpeak 520：Query 账号或密码错误，请修改连接凭据后重试"
	}
	if e.Extra != "" {
		return fmt.Sprintf("TeamSpeak %d: %s (%s)", e.Code, e.Message, e.Extra)
	}
	return fmt.Sprintf("TeamSpeak %d: %s", e.Code, e.Message)
}

var queryRetry = regexp.MustCompile(`you may retry in ([0-9]+) seconds`)

func (p *QueryPool) Do(ctx context.Context, v Server, command string, params map[string]string, flags []string) ([]map[string]string, error) {
	return p.do(ctx, v, command, params, flags, nil)
}

// Identity leases fail after any observed client departure or Query reconnect,
// including when TeamSpeak reuses the same numeric client ID.
func (p *QueryPool) Identity(ctx context.Context, v Server, clid string) (map[string]string, QueryLease, error) {
	lease := QueryLease{ClientID: clid}
	rows, err := p.do(ctx, v, "clientinfo", map[string]string{"clid": clid}, nil, &lease)
	if err != nil {
		return nil, lease, err
	}
	if len(rows) != 1 {
		return nil, lease, errors.New("身份信息不完整")
	}
	return rows[0], lease, nil
}
func (p *QueryPool) do(ctx context.Context, v Server, command string, params map[string]string, flags []string, lease *QueryLease) (rows []map[string]string, err error) {
	p.mu.Lock()
	if p.clients == nil {
		p.clients = map[string]*queryClient{}
	}
	c := p.clients[v.ID]
	if c == nil {
		c = &queryClient{}
		p.clients[v.ID] = c
	}
	p.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		var qe *QueryError
		if errors.As(err, &qe) {
			if qe.Code == 520 {
				c.loginError = err
				c.close()
			}
			if qe.Code == 3329 || qe.Code == 3331 {
				delay := 600
				if match := queryRetry.FindStringSubmatch(qe.Extra); len(match) == 2 {
					if n, e := strconv.Atoi(match[1]); e == nil && n > 0 && n <= 86400 {
						delay = n
					}
				}
				c.blockedUntil = time.Now().Add(time.Duration(delay+1) * time.Second)
				c.close()
			}
		}
	}()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if c.config.QueryAddress != v.QueryAddress || c.config.Username != v.Username || c.config.Password != v.Password || c.config.ServerID != v.ServerID {
		c.close()
		c.config = v
		c.loginError = nil
		c.blockedUntil = time.Time{}
	}
	if c.loginError != nil {
		return nil, c.loginError
	}
	if remaining := time.Until(c.blockedUntil); remaining > 0 {
		return nil, fmt.Errorf("TeamSpeak Query 临时封禁，还需等待 %d 秒；已停止重连", int(remaining.Seconds())+1)
	}
	// Idle Query sockets may have been closed by the server. Probe before the
	// requested command, so an uncertain mutation is never replayed.
	if c.conn != nil && time.Since(c.lastUsed) > time.Minute {
		if _, e := c.run(ctx, "whoami", nil, nil); e != nil {
			var qe *QueryError
			if errors.As(e, &qe) {
				return nil, e
			}
			c.close()
		}
	}
	if c.conn == nil {
		dialer := net.Dialer{Timeout: 5 * time.Second}
		conn, e := dialer.DialContext(ctx, "tcp", v.QueryAddress)
		if e != nil {
			return nil, fmt.Errorf("连接 Query 失败: %w", e)
		}
		c.conn = conn
		c.connectionID = rand.Text()
		c.departures = map[string]uint64{}
		c.watching = false
		c.scanner = bufio.NewScanner(conn)
		c.scanner.Buffer(make([]byte, 4096), 8<<20)
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
		if !c.scanner.Scan() || strings.TrimSpace(c.scanner.Text()) != "TS3" {
			c.close()
			return nil, errors.New("不是 TeamSpeak TCP ServerQuery 端口（通常为 10011）")
		}
		if !c.scanner.Scan() {
			c.close()
			return nil, errors.New("Query 欢迎信息不完整")
		}
		if v.Username != "" {
			if _, e = c.run(ctx, "login", map[string]string{"client_login_name": v.Username, "client_login_password": v.Password}, nil); e != nil {
				c.close()
				return nil, e
			}
		}
		if _, e = c.run(ctx, "use", map[string]string{"sid": strconv.Itoa(v.ServerID)}, nil); e != nil {
			c.close()
			return nil, e
		}
	}
	if lease != nil && !c.watching {
		if _, err := c.run(ctx, "servernotifyregister", map[string]string{"event": "server"}, nil); err != nil {
			c.close()
			return nil, err
		}
		c.watching = true
	}
	rows, err = c.run(ctx, command, params, flags)
	if lease != nil {
		lease.Connection = c.connectionID
		lease.Departures = c.departures[lease.ClientID]
	}
	var qe *QueryError
	if err != nil && !errors.As(err, &qe) {
		c.close()
		return nil, fmt.Errorf("Query 连接中断，操作结果未确认，请刷新状态后再决定是否重试: %w", err)
	}
	return rows, err
}
func (c *queryClient) close() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = nil
	c.scanner = nil
}
func (p *QueryPool) Invalidate(id string) {
	p.mu.Lock()
	c := p.clients[id]
	delete(p.clients, id)
	p.mu.Unlock()
	if c != nil {
		c.mu.Lock()
		c.close()
		c.mu.Unlock()
	}
}
func (p *QueryPool) Close() {
	p.mu.Lock()
	clients := p.clients
	p.clients = nil
	p.mu.Unlock()
	for _, c := range clients {
		c.mu.Lock()
		c.close()
		c.mu.Unlock()
	}
}
func (c *queryClient) run(ctx context.Context, name string, params map[string]string, flags []string) ([]map[string]string, error) {
	defer func() { c.lastUsed = time.Now() }()
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := c.conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make([][2]string, 0, len(keys))
	for _, k := range keys {
		ordered = append(ordered, [2]string{k, params[k]})
	}
	line := commands.BuildCommandOrdered(name, ordered)
	for _, flag := range flags {
		line += " " + flag
	}
	if _, err := fmt.Fprint(c.conn, line+"\n"); err != nil {
		return nil, err
	}
	rows := []map[string]string{}
	total := 0
	for c.scanner.Scan() {
		line := strings.TrimSpace(c.scanner.Text())
		if line == "" {
			continue
		}
		total += len(line)
		if total > 16<<20 {
			return nil, errors.New("Query 响应超过 16 MiB")
		}
		if strings.HasPrefix(line, "notifyclientleftview ") {
			for _, part := range strings.Split(strings.TrimPrefix(line, "notifyclientleftview "), "|") {
				clid := parseQueryRow(part)["clid"]
				if n, e := strconv.ParseUint(clid, 10, 16); e == nil && n > 0 {
					c.departures[clid]++
				}
			}
			continue
		}
		if strings.HasPrefix(line, "notify") {
			continue
		}
		if strings.HasPrefix(line, "error ") {
			row := parseQueryRow(strings.TrimPrefix(line, "error "))
			id, e := strconv.Atoi(row["id"])
			if e != nil {
				return nil, errors.New("无效的 Query 状态回复")
			}
			// These list commands use database_empty_result for an empty list.
			// Preserve the error for commands that require a matching record.
			if id == 1281 && (strings.HasSuffix(name, "permlist") || slices.Contains([]string{"ftgetfilelist", "complainlist", "tokenlist", "servertemppasswordlist", "banlist", "apikeylist", "messagelist", "clientdblist", "clientlist", "servergroupclientlist", "channelgroupclientlist", "servergroupsbyclientid"}, name)) {
				return []map[string]string{}, nil
			}
			if id != 0 {
				return nil, &QueryError{Code: id, Message: row["msg"], Extra: row["extra_msg"]}
			}
			return rows, nil
		}
		for _, row := range strings.Split(line, "|") {
			rows = append(rows, parseQueryRow(row))
		}
	}
	if e := c.scanner.Err(); e != nil {
		return nil, e
	}
	return nil, errors.New("Query 连接已关闭")
}
func parseQueryRow(line string) map[string]string {
	row := map[string]string{}
	for _, part := range strings.Fields(line) {
		// TeamSpeak emits empty values as a bare key, without an equals sign.
		key, value, _ := strings.Cut(part, "=")
		row[key] = commands.Unescape(value)
	}
	return row
}

type Field struct {
	Name     string      `json:"name"`
	Label    string      `json:"label"`
	Required bool        `json:"required,omitempty"`
	Secret   bool        `json:"secret,omitempty"`
	Section  string      `json:"section,omitempty"`
	Input    string      `json:"input,omitempty"`
	Hint     string      `json:"hint,omitempty"`
	Options  [][2]string `json:"options,omitempty"`
}
type Command struct {
	Name       string   `json:"name"`
	Label      string   `json:"label"`
	Domain     string   `json:"domain"`
	Capability string   `json:"capability"`
	Write      bool     `json:"write"`
	Fields     []Field  `json:"fields"`
	Flags      []string `json:"-"`
}

func field(name, label string) Field    { return Field{Name: name, Label: label, Required: true} }
func optional(name, label string) Field { return Field{Name: name, Label: label} }

var CommandCatalog = []Command{
	{Name: "serverlist", Label: "虚拟服务器列表", Domain: "overview", Capability: "connections.manage"},
	{Name: "instanceinfo", Label: "实例信息", Domain: "overview", Capability: "connections.manage"},
	{Name: "hostinfo", Label: "主机连接信息", Domain: "overview", Capability: "connections.manage"},
	{Name: "serverrequestconnectioninfo", Label: "服务器连接统计", Domain: "overview", Capability: "servers.read"},
	{Name: "version", Label: "服务器版本", Domain: "overview", Capability: "servers.read"},
	{Name: "serverinfo", Label: "服务器信息", Domain: "overview", Capability: "servers.read"},
	{Name: "serveredit", Label: "服务器设置", Domain: "overview", Capability: "servers.manage", Write: true, Fields: serverSettingsFields},
	{Name: "channellist", Label: "频道", Domain: "channels", Capability: "channels.read", Flags: []string{"-topic", "-flags", "-voice", "-limits"}},
	{Name: "channelinfo", Label: "频道详情", Domain: "channels", Capability: "channels.read", Fields: []Field{field("cid", "频道 ID")}},
	{Name: "channelcreate", Label: "新建频道", Domain: "channels", Capability: "channels.manage", Write: true, Fields: []Field{field("channel_name", "名称"), optional("cpid", "父频道 ID"), optional("channel_topic", "主题"), optional("channel_description", "描述"), optional("channel_codec", "编码（Opus Music 为 5）"), optional("channel_codec_quality", "音质（0–10）"), optional("channel_flag_permanent", "永久频道（1/0）")}},
	{Name: "channeledit", Label: "编辑频道", Domain: "channels", Capability: "channels.manage", Write: true, Fields: []Field{field("cid", "频道 ID"), optional("channel_name", "名称"), optional("channel_topic", "主题"), optional("channel_description", "描述"), optional("channel_codec", "编码"), optional("channel_codec_quality", "音质"), {Name: "channel_password", Label: "密码", Secret: true}}},
	{Name: "channelmove", Label: "移动频道", Domain: "channels", Capability: "channels.manage", Write: true, Fields: []Field{field("cid", "频道 ID"), field("cpid", "父频道 ID"), optional("order", "前一个频道 ID")}},
	{Name: "channeldelete", Label: "删除频道", Domain: "channels", Capability: "channels.manage", Write: true, Fields: []Field{field("cid", "频道 ID"), optional("force", "强制删除非空频道（1/0）")}},
	{Name: "clientlist", Label: "在线用户", Domain: "clients", Capability: "clients.read", Flags: []string{"-uid", "-away", "-voice", "-groups"}},
	{Name: "clientdblist", Label: "身份库", Domain: "clients", Capability: "clients.read", Fields: []Field{optional("start", "起始位置"), optional("duration", "数量")}},
	{Name: "clientinfo", Label: "用户详情", Domain: "clients", Capability: "clients.read", Fields: []Field{field("clid", "在线用户 ID")}},
	{Name: "clientdbinfo", Label: "身份详情", Domain: "clients", Capability: "clients.read", Fields: []Field{field("cldbid", "用户身份")}},
	{Name: "clientdbedit", Label: "编辑用户描述", Domain: "clients", Capability: "clients.manage", Write: true, Fields: []Field{field("cldbid", "用户身份"), optional("client_description", "用户描述")}},
	{Name: "clientdbdelete", Label: "删除离线身份资料", Domain: "clients", Capability: "clients.manage", Write: true, Fields: []Field{field("cldbid", "用户身份"), field("expected_uid", "所选身份校验")}},
	{Name: "clientedit", Label: "编辑在线用户资料", Domain: "clients", Capability: "clients.manage", Write: true, Fields: []Field{field("clid", "在线用户 ID"), optional("client_nickname", "昵称"), optional("client_description", "用户描述"), optional("client_is_talker", "允许发言（1/0）")}},
	{Name: "clientmove", Label: "移动用户", Domain: "clients", Capability: "clients.manage", Write: true, Fields: []Field{field("clid", "在线用户 ID"), field("cid", "目标频道 ID"), {Name: "cpw", Label: "频道密码", Secret: true}}},
	{Name: "clientkick", Label: "踢出用户", Domain: "clients", Capability: "clients.manage", Write: true, Fields: []Field{field("clid", "在线用户 ID"), field("reasonid", "范围（4 频道 / 5 服务器）"), optional("reasonmsg", "原因")}},
	{Name: "clientpoke", Label: "戳一戳", Domain: "clients", Capability: "messages.send", Write: true, Fields: []Field{field("clid", "在线用户 ID"), field("msg", "消息")}},
	{Name: "servergrouplist", Label: "服务器组", Domain: "permissions", Capability: "permissions.read"},
	{Name: "channelgrouplist", Label: "频道组", Domain: "permissions", Capability: "permissions.read"},
	{Name: "permissionlist", Label: "权限定义", Domain: "permissions", Capability: "permissions.read"},
	{Name: "servergrouppermlist", Label: "组权限", Domain: "permissions", Capability: "permissions.read", Fields: []Field{field("sgid", "服务器组 ID")}, Flags: []string{"-permsid"}},
	{Name: "servergroupadd", Label: "新建服务器组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("name", "名称"), optional("type", "组类型（普通组 1）")}},
	{Name: "servergroupaddclient", Label: "添加组成员", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("sgid", "服务器组 ID"), field("cldbid", "身份库 ID")}},
	{Name: "servergroupdelclient", Label: "移除组成员", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("sgid", "服务器组 ID"), field("cldbid", "身份库 ID")}},
	{Name: "servergroupaddperm", Label: "设置组权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("sgid", "服务器组 ID"), field("permsid", "权限名称"), field("permvalue", "值"), field("permnegated", "否定（1/0）"), field("permskip", "跳过（1/0）")}},
	{Name: "servergroupdelperm", Label: "移除服务器组权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("sgid", "服务器组"), field("permsid", "权限项目")}},
	{Name: "servergrouprename", Label: "重命名服务器组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("sgid", "服务器组"), field("name", "新名称")}},
	{Name: "servergroupdel", Label: "删除服务器组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("sgid", "服务器组"), field("force", "有成员时强制删除")}},
	{Name: "servergroupcopy", Label: "复制服务器组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("ssgid", "来源服务器组"), field("tsgid", "目标服务器组（0 新建）"), field("name", "副本名称"), field("type", "组类型")}},
	{Name: "channelgroupadd", Label: "新建频道组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("name", "名称"), optional("type", "组类型")}},
	{Name: "channelgrouppermlist", Label: "频道组权限", Domain: "permissions", Capability: "permissions.read", Fields: []Field{field("cgid", "频道组")}, Flags: []string{"-permsid"}},
	{Name: "channelgroupaddperm", Label: "设置频道组权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cgid", "频道组"), field("permsid", "权限项目"), field("permvalue", "权限值")}},
	{Name: "channelgroupdelperm", Label: "移除频道组权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cgid", "频道组"), field("permsid", "权限项目")}},
	{Name: "channelgrouprename", Label: "重命名频道组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cgid", "频道组"), field("name", "新名称")}},
	{Name: "channelgroupdel", Label: "删除频道组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cgid", "频道组"), field("force", "有成员时强制删除")}},
	{Name: "channelgroupcopy", Label: "复制频道组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("scgid", "来源频道组"), field("tcgid", "目标频道组（0 新建）"), field("name", "副本名称"), field("type", "组类型")}},
	{Name: "servergroupclientlist", Label: "服务器组成员", Domain: "permissions", Capability: "permissions.read", Fields: []Field{field("sgid", "服务器组")}, Flags: []string{"-names"}},
	{Name: "channelgroupclientlist", Label: "频道组成员", Domain: "permissions", Capability: "permissions.read", Fields: []Field{optional("cid", "频道"), optional("cldbid", "用户身份"), optional("cgid", "频道组")}},
	{Name: "setclientchannelgroup", Label: "设置用户的频道组", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cid", "频道"), field("cldbid", "用户身份"), field("cgid", "频道组")}},
	{Name: "channelpermlist", Label: "频道权限", Domain: "permissions", Capability: "permissions.read", Fields: []Field{field("cid", "频道")}, Flags: []string{"-permsid"}},
	{Name: "channeladdperm", Label: "设置频道权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cid", "频道"), field("permsid", "权限项目"), field("permvalue", "权限值")}},
	{Name: "channeldelperm", Label: "移除频道权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cid", "频道"), field("permsid", "权限项目")}},
	{Name: "clientpermlist", Label: "用户权限", Domain: "permissions", Capability: "permissions.read", Fields: []Field{field("cldbid", "用户身份")}, Flags: []string{"-permsid"}},
	{Name: "clientaddperm", Label: "设置用户权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cldbid", "用户身份"), field("permsid", "权限项目"), field("permvalue", "权限值"), field("permskip", "跳过频道覆盖")}},
	{Name: "clientdelperm", Label: "移除用户权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cldbid", "用户身份"), field("permsid", "权限项目")}},
	{Name: "channelclientpermlist", Label: "频道内用户权限", Domain: "permissions", Capability: "permissions.read", Fields: []Field{field("cid", "频道"), field("cldbid", "用户身份")}, Flags: []string{"-permsid"}},
	{Name: "channelclientaddperm", Label: "设置频道内用户权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cid", "频道"), field("cldbid", "用户身份"), field("permsid", "权限项目"), field("permvalue", "权限值")}},
	{Name: "channelclientdelperm", Label: "移除频道内用户权限", Domain: "permissions", Capability: "permissions.manage", Write: true, Fields: []Field{field("cid", "频道"), field("cldbid", "用户身份"), field("permsid", "权限项目")}},
	{Name: "banlist", Label: "封禁", Domain: "access", Capability: "access.read", Fields: []Field{optional("start", "起始位置"), optional("duration", "每页数量")}},
	{Name: "banadd", Label: "添加封禁", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{optional("ip", "IP 规则"), optional("name", "昵称规则"), optional("uid", "身份 UID"), optional("mytsid", "myTeamSpeak 身份"), optional("lastnickname", "用户昵称"), optional("time", "时长（秒，0 永久）"), optional("banreason", "原因")}},
	{Name: "banclient", Label: "封禁在线成员", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{field("clid", "在线成员"), field("expected_uid", "所选成员身份校验"), optional("time", "时长（秒，0 永久）"), optional("banreason", "原因")}},
	{Name: "bandel", Label: "解除封禁", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{field("banid", "封禁 ID")}},
	{Name: "bandelall", Label: "解除全部封禁", Domain: "access", Capability: "access.manage", Write: true},
	{Name: "tokenlist", Label: "特权密钥", Domain: "access", Capability: "access.manage"},
	{Name: "tokenadd", Label: "新建特权密钥", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{field("tokentype", "类型（0 服务器组 / 1 频道组）"), field("tokenid1", "组 ID"), field("tokenid2", "频道 ID（服务器组填 0）"), optional("tokendescription", "说明")}},
	{Name: "tokendelete", Label: "删除特权密钥", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{{Name: "token", Label: "密钥", Required: true, Secret: true}}},
	{Name: "complainlist", Label: "投诉", Domain: "access", Capability: "access.read"},
	{Name: "complainadd", Label: "添加投诉", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{field("tcldbid", "被投诉用户"), field("message", "投诉原因")}},
	{Name: "complaindel", Label: "撤销投诉", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{field("tcldbid", "被投诉用户"), field("fcldbid", "投诉人")}},
	{Name: "complaindelall", Label: "清除用户的全部投诉", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{field("tcldbid", "被投诉用户")}},
	{Name: "servertemppasswordlist", Label: "临时密码", Domain: "access", Capability: "access.manage"},
	{Name: "servertemppasswordadd", Label: "创建临时密码", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{{Name: "pw", Label: "临时密码", Required: true, Secret: true}, optional("desc", "用途说明"), field("duration", "有效期（秒）"), field("tcid", "加入频道"), {Name: "tcpw", Label: "频道密码", Secret: true}}},
	{Name: "servertemppassworddel", Label: "撤销临时密码", Domain: "access", Capability: "access.manage", Write: true, Fields: []Field{{Name: "pw", Label: "临时密码", Required: true, Secret: true}}},
	{Name: "ftlist", Label: "活动文件传输", Domain: "files", Capability: "files.read"},
	{Name: "ftstop", Label: "停止文件传输", Domain: "files", Capability: "files.manage", Write: true, Fields: []Field{field("serverftfid", "服务器端传输 ID"), field("delete", "删除未完成文件（1/0）")}},
	{Name: "ftgetfilelist", Label: "频道文件", Domain: "files", Capability: "files.read", Fields: []Field{field("cid", "频道 ID"), field("path", "路径"), {Name: "cpw", Label: "频道密码", Secret: true}}},
	{Name: "ftcreatedir", Label: "新建目录", Domain: "files", Capability: "files.manage", Write: true, Fields: []Field{field("cid", "频道 ID"), field("dirname", "目录路径"), {Name: "cpw", Label: "频道密码", Secret: true}}},
	{Name: "ftdeletefile", Label: "删除文件", Domain: "files", Capability: "files.manage", Write: true, Fields: []Field{field("cid", "频道 ID"), field("name", "文件路径"), {Name: "cpw", Label: "频道密码", Secret: true}}},

	{Name: "ftgetfileinfo", Label: "文件信息", Domain: "files", Capability: "files.read", Fields: []Field{field("cid", "频道"), field("name", "文件路径"), {Name: "cpw", Label: "频道密码", Secret: true}}},
	{Name: "ftrenamefile", Label: "重命名或移动文件", Domain: "files", Capability: "files.manage", Write: true, Fields: []Field{field("cid", "来源频道"), field("oldname", "原路径"), field("newname", "新路径"), optional("tcid", "目标频道"), {Name: "cpw", Label: "来源频道密码", Secret: true}, {Name: "tcpw", Label: "目标频道密码", Secret: true}}},

	{Name: "logview", Label: "服务器日志", Domain: "logs", Capability: "logs.read", Fields: []Field{optional("lines", "行数（最多 100）"), optional("reverse", "倒序（1/0）"), optional("instance", "实例日志（1/0）"), optional("begin_pos", "日志位置")}},
	{Name: "apikeylist", Label: "API 密钥", Domain: "access", Capability: "connections.manage", Fields: []Field{optional("start", "起始位置"), optional("duration", "每页数量")}},
	{Name: "apikeyadd", Label: "创建 API 密钥", Domain: "access", Capability: "connections.manage", Write: true, Fields: []Field{field("scope", "权限范围（manage / write / read）"), optional("lifetime", "有效期（天，0 永久）")}},
	{Name: "apikeydel", Label: "撤销 API 密钥", Domain: "access", Capability: "connections.manage", Write: true, Fields: []Field{field("id", "密钥 ID")}},
	{Name: "messagelist", Label: "离线消息", Domain: "messages", Capability: "messages.read"},
	{Name: "messageget", Label: "查看离线消息", Domain: "messages", Capability: "messages.read", Fields: []Field{field("msgid", "消息")}},
	{Name: "messageadd", Label: "发送离线消息", Domain: "messages", Capability: "messages.send", Write: true, Fields: []Field{field("cluid", "用户身份 UID"), field("subject", "主题"), field("message", "内容")}},
	{Name: "messagedel", Label: "删除离线消息", Domain: "messages", Capability: "messages.manage", Write: true, Fields: []Field{field("msgid", "消息")}},
	{Name: "messageupdateflag", Label: "标记离线消息", Domain: "messages", Capability: "messages.manage", Write: true, Fields: []Field{field("msgid", "消息"), field("flag", "已读（1/0）")}},
	{Name: "sendtextmessage", Label: "发送消息", Domain: "messages", Capability: "messages.send", Write: true, Fields: []Field{field("targetmode", "范围（1 用户 / 2 频道 / 3 服务器）"), field("target", "目标 ID"), field("msg", "内容")}},
}

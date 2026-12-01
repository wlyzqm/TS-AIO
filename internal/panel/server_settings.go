package panel

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The native serveredit fields, grouped for the settings editor. Port changes
// belong to connection/lifecycle management because bots also use that address.
var serverSettingsFields = []Field{
	{Name: "virtualserver_name", Label: "服务器名称", Section: "基础", Input: "text"},
	{Name: "virtualserver_name_phonetic", Label: "语音播报名称", Section: "基础", Input: "text"},
	{Name: "virtualserver_welcomemessage", Label: "欢迎消息", Section: "基础", Input: "textarea", Hint: "用户连接时显示，可使用 TeamSpeak BBCode。"},
	{Name: "virtualserver_maxclients", Label: "最大人数", Section: "基础", Input: "integer", Hint: "受 TeamSpeak 许可证上限限制。"},
	{Name: "virtualserver_reserved_slots", Label: "预留席位", Section: "基础", Input: "integer", Hint: "为有预留席位权限的用户保留。"},
	{Name: "virtualserver_autostart", Label: "随 TeamSpeak 服务自动启动", Section: "基础", Input: "boolean"},
	{Name: "virtualserver_weblist_enabled", Label: "显示在公开服务器列表", Section: "基础", Input: "boolean"},
	{Name: "virtualserver_password", Label: "服务器密码", Section: "访问与语音", Secret: true, Input: "text", Hint: "仅影响此 TeamSpeak 服务器的连接密码，与面板登录密码不同。"},
	{Name: "virtualserver_needed_identity_security_level", Label: "最低身份安全等级", Section: "访问与语音", Input: "integer", Hint: "提高后，低等级身份需要在 TS 客户端提升身份等级才能连接。"},
	{Name: "virtualserver_default_server_group", Label: "新用户默认服务器组", Section: "访问与语音", Input: "servergroups"},
	{Name: "virtualserver_default_channel_group", Label: "默认频道组", Section: "访问与语音", Input: "channelgroups"},
	{Name: "virtualserver_default_channel_admin_group", Label: "创建频道后获得的频道组", Section: "访问与语音", Input: "channelgroups"},
	{Name: "virtualserver_codec_encryption_mode", Label: "语音加密", Section: "访问与语音", Input: "select", Options: [][2]string{{"0", "按频道设置"}, {"1", "全部关闭"}, {"2", "全部启用"}}},
	{Name: "virtualserver_min_clients_in_channel_before_forced_silence", Label: "强制静音的频道人数阈值", Section: "访问与语音", Input: "integer"},
	{Name: "virtualserver_priority_speaker_dimm_modificator", Label: "优先发言者触发的音量衰减（dB）", Section: "访问与语音", Input: "decimal", Hint: "负值会降低其他人的声音；0 表示不衰减。"},
	{Name: "virtualserver_hostmessage", Label: "主机消息", Section: "消息与外观", Input: "textarea", Hint: "最多 200 个字符。"},
	{Name: "virtualserver_hostmessage_mode", Label: "主机消息显示方式", Section: "消息与外观", Input: "select", Options: [][2]string{{"0", "不显示"}, {"1", "聊天日志"}, {"2", "弹窗"}, {"3", "弹窗后断开连接"}}, Hint: "“弹窗后断开连接”会阻止用户继续连接，请谨慎选择。"},
	{Name: "virtualserver_hostbanner_gfx_url", Label: "横幅图片地址", Section: "消息与外观", Input: "text"},
	{Name: "virtualserver_hostbanner_url", Label: "点击横幅打开的地址", Section: "消息与外观", Input: "text"},
	{Name: "virtualserver_hostbanner_mode", Label: "横幅缩放", Section: "消息与外观", Input: "select", Options: [][2]string{{"0", "原始大小"}, {"1", "拉伸填充"}, {"2", "保持比例"}}},
	{Name: "virtualserver_hostbanner_gfx_interval", Label: "横幅刷新间隔（秒）", Section: "消息与外观", Input: "integer"},
	{Name: "virtualserver_hostbutton_tooltip", Label: "主机按钮提示", Section: "消息与外观", Input: "text"},
	{Name: "virtualserver_hostbutton_gfx_url", Label: "主机按钮图片地址", Section: "消息与外观", Input: "text"},
	{Name: "virtualserver_hostbutton_url", Label: "点击主机按钮打开的地址", Section: "消息与外观", Input: "text"},
	{Name: "virtualserver_max_download_total_bandwidth", Label: "总下载限速（字节/秒）", Section: "文件传输", Input: "integer", Hint: "18446744073709551615 为 TS 默认最大值；0 不代表不限速。"},
	{Name: "virtualserver_max_upload_total_bandwidth", Label: "总上传限速（字节/秒）", Section: "文件传输", Input: "integer", Hint: "所有用户共享此服务器限速，另受实例限速和用户权限限制。"},
	{Name: "virtualserver_download_quota", Label: "每月下载配额（MB）", Section: "文件传输", Input: "integer", Hint: "18446744073709551615 为 TS 默认最大值。"},
	{Name: "virtualserver_upload_quota", Label: "每月上传配额（MB）", Section: "文件传输", Input: "integer", Hint: "18446744073709551615 为 TS 默认最大值。"},
	{Name: "virtualserver_complain_autoban_count", Label: "触发自动封禁的投诉数", Section: "防刷与投诉", Input: "integer"},
	{Name: "virtualserver_complain_autoban_time", Label: "投诉自动封禁时长（秒）", Section: "防刷与投诉", Input: "integer"},
	{Name: "virtualserver_complain_remove_time", Label: "投诉记录保留时长（秒）", Section: "防刷与投诉", Input: "integer"},
	{Name: "virtualserver_antiflood_points_tick_reduce", Label: "每个周期扣除的防刷积分", Section: "防刷与投诉", Input: "integer"},
	{Name: "virtualserver_antiflood_points_needed_command_block", Label: "阻止指令的积分阈值", Section: "防刷与投诉", Input: "integer"},
	{Name: "virtualserver_antiflood_points_needed_plugin_block", Label: "阻止插件消息的积分阈值", Section: "防刷与投诉", Input: "integer", Hint: "0 表示使用指令阻止阈值。"},
	{Name: "virtualserver_antiflood_points_needed_ip_block", Label: "封禁 IP 的积分阈值", Section: "防刷与投诉", Input: "integer"},
	{Name: "virtualserver_log_client", Label: "记录用户事件", Section: "日志与兼容", Input: "boolean"},
	{Name: "virtualserver_log_query", Label: "记录 Query 事件", Section: "日志与兼容", Input: "boolean"},
	{Name: "virtualserver_log_channel", Label: "记录频道事件", Section: "日志与兼容", Input: "boolean"},
	{Name: "virtualserver_log_permissions", Label: "记录权限变更", Section: "日志与兼容", Input: "boolean"},
	{Name: "virtualserver_log_server", Label: "记录服务器事件", Section: "日志与兼容", Input: "boolean"},
	{Name: "virtualserver_log_filetransfer", Label: "记录文件传输", Section: "日志与兼容", Input: "boolean"},
	{Name: "virtualserver_min_client_version", Label: "桌面客户端最低构建号", Section: "日志与兼容", Input: "integer", Hint: "使用 TS 构建号，不是 3.x 这样的版本名称。"},
	{Name: "virtualserver_min_android_version", Label: "Android 最低构建号", Section: "日志与兼容", Input: "integer"},
	{Name: "virtualserver_min_ios_version", Label: "iOS 最低构建号", Section: "日志与兼容", Input: "integer"},
}

func validateServerSettings(params map[string]string) error {
	if len(params) == 0 {
		return bad("请至少修改一项设置")
	}
	for _, f := range serverSettingsFields {
		raw, present := params[f.Name]
		if !present {
			continue
		}
		invalid := false
		switch f.Input {
		case "integer":
			_, err := strconv.ParseUint(raw, 10, 64)
			invalid = err != nil || strings.HasPrefix(raw, "+")
		case "decimal":
			n, err := strconv.ParseFloat(raw, 64)
			invalid = err != nil || math.IsNaN(n) || math.IsInf(n, 0)
		case "boolean":
			invalid = raw != "0" && raw != "1"
		case "select":
			invalid = !slices.ContainsFunc(f.Options, func(o [2]string) bool { return o[0] == raw })
		case "servergroups", "channelgroups":
			_, err := positiveID(raw)
			invalid = err != nil
		}
		if invalid {
			return bad(f.Label + "：数值或选项无效")
		}
		if f.Name == "virtualserver_name" && (strings.TrimSpace(raw) == "" || utf8.RuneCountInString(raw) > 64) {
			return bad("服务器名称须为 1–64 个字符")
		}
		if f.Name == "virtualserver_welcomemessage" && len(raw) > 1024 {
			return bad("欢迎消息最多 1024 字节")
		}
		if f.Name == "virtualserver_hostmessage" && utf8.RuneCountInString(raw) > 200 {
			return bad("主机消息最多 200 个字符")
		}
		if f.Name == "virtualserver_hostbutton_tooltip" && utf8.RuneCountInString(raw) > 50 {
			return bad("主机按钮提示最多 50 个字符")
		}
	}
	return nil
}

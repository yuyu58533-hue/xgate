package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sync"
)

// XUI 对接本机的 3x-ui 面板。
// 面板端口与 webBasePath 都是安装时随机生成的，这里从 x-ui 命令行读出来，
// API token 同样由 `x-ui setting -getApiToken` 提供（没有时它会自动生成一个）。
type XUI struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	BasePath string `json:"base_path"`
	Scheme   string `json:"scheme"`
	token    string
	client   *http.Client
	// workDir 是 fanout 的工作目录，新建 TLS 入站时自签证书落在这里。
	workDir string
}

// base 返回访问面板用的前缀。
func (x *XUI) base() string {
	return fmt.Sprintf("%s://%s:%d%s", x.Scheme, x.Host, x.Port, x.BasePath)
}

func (x *XUI) Kind() string { return "3x-ui" }

func (x *XUI) Describe() string {
	return fmt.Sprintf("接管本机 3x-ui 面板（%s:%d）", x.Host, x.Port)
}

const (
	// 面板主程序，用来读设置和取 API token
	xuiBinary = "/usr/local/x-ui/x-ui"
	// 交互式管理脚本，第 11 项会打印面板的对外访问地址
	xuiMenu = "/usr/bin/x-ui"
)

// 每次调用 `x-ui setting -getApiToken` 面板都会新生成一个 token 且不回收，
// 重启多了会把面板的 api_tokens 表撑爆。所以：进程内缓存复用，
// 跨重启则把 token 落盘（<workDir>/xui-token），下次先验证旧的还能不能用，
// 能用就不再新建。
var (
	cachedToken   string
	cachedTokenMu sync.Mutex
)

// xuiTokenFile 是 token 落盘的文件名，放在 fanout 工作目录下。
const xuiTokenFile = "xui-token"

var (
	// 值一律限定在本行之内取：`\s*` 会跨过换行，字段为空时会把下一行的内容当成值。
	reXUIPort = regexp.MustCompile(`(?m)^port:[^\S\r\n]*(\d+)`)
	reXUIBase = regexp.MustCompile(`(?m)^webBasePath:[^\S\r\n]*(\S+)`)
	// 只认 "apiToken: xxx" 这一行，避免匹配到提示文字里的长单词
	reXUIToken = regexp.MustCompile(`(?m)^apiToken:[^\S\r\n]*([A-Za-z0-9]+)`)
	// 面板开了 TLS 时 setting -show 打印 "Panel is secure with SSL"，
	// 没开则打印 "Warning: Panel is not secure with SSL"——后者包含前者，必须先排除。
	reXUISSLOff = regexp.MustCompile(`(?i)panel is not secure with ssl`)
	reXUISSLOn  = regexp.MustCompile(`(?i)panel is secure with ssl`)
	// 兜底：证书路径非空也说明启用了 TLS
	reXUICert = regexp.MustCompile(`(?m)^cert:[^\S\r\n]*(\S+)`)
	// x-ui 菜单第 11 项打印的 Access URL，绑了域名时给的是域名而不是 IP
	reXUIAccessURL = regexp.MustCompile(`Access URL:\s*(https?)://([^:/\s]+):(\d+)(\S*)`)
	reANSI         = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

// xrayConfig 是 /panel/api/xray/ 返回的结构。
// 注意 obj 本身是一个 JSON 字符串，要二次解析。
type xrayConfig struct {
	OutboundTestURL string          `json:"outboundTestUrl"`
	XraySetting     json.RawMessage `json:"xraySetting"`
}

// Inbound 是面板里已有的一个入站。
type Inbound struct {
	Stack    string `json:"stack"`
	ID       int    `json:"id"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Remark   string `json:"remark"`
	Enable   bool   `json:"enable"`
	Tag      string `json:"tag"`      // Xray 里的 inboundTag
	BoundTo  string `json:"bound_to"` // 已绑定的节点主机名，空表示未绑定
	BoundUp  bool   `json:"bound_up"` // 绑定的节点当前是否有运行中的隧道
}

// 出站与路由规则统一带这个前缀，便于识别与清理，不碰用户手工加的条目。
const xuiTagPrefix = "miku-"

// InboundDetail 是某个入站的完整信息，用于在 fanout 里直接查看而不必跳到面板。
type InboundDetail struct {
	Inbound
	Clients []ClientInfo `json:"clients"`
	Links   []string     `json:"links"`
	Listen  string       `json:"listen"`
	Network string       `json:"network"`
	TLS     string       `json:"tls"`
}

type ClientInfo struct {
	BoundTo string `json:"bound_to,omitempty"`
	Email   string `json:"email"`
	ID      string `json:"id"`
	Enable  bool   `json:"enable"`
}

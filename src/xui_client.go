package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
)

// asObject 兼容字段是对象或是被编码成字符串的两种情况。
func asObject(v any) (map[string]any, error) {
	switch t := v.(type) {
	case map[string]any:
		return t, nil
	case string:
		var m map[string]any
		if err := json.Unmarshal([]byte(t), &m); err != nil {
			return nil, err
		}
		return m, nil
	}
	return nil, fmt.Errorf("无法解析为对象")
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// addInbound 通过面板 API 新建一个入站，返回新入站的 id。这个端点收 JSON 体。
func (x *XUI) addInbound(payload map[string]any) (int, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	endpoint := x.base() + "/panel/api/inbounds/add"
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := x.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var envelope struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
		Obj     struct {
			ID int `json:"id"`
		} `json:"obj"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return 0, fmt.Errorf("解析响应失败: %s", strings.TrimSpace(string(raw)))
	}
	if !envelope.Success {
		return 0, fmt.Errorf("%s", envelope.Msg)
	}
	return envelope.Obj.ID, nil
}

// attachClients 把模板入站上的客户端挂到新建的入站，实现一套凭据走多个出口。
func (x *XUI) attachClients(emails []string, inboundID int) error {
	for _, email := range emails {
		err := x.attachOnce(email, inboundID)
		if err == nil {
			continue
		}
		// 面板在 inbounds/add 里内联建的客户端会同步进 clients 表，
		// 却不写 client_inbounds 关联。attach 看到 email 已存在但查不到关联，
		// 就当成新建去插入，撞上 clients.email 的唯一索引报 Duplicate。
		// 先调一次 update 让面板把这条记录补全，再 attach 就能成功。
		if !isDuplicateEmail(err) {
			return err
		}
		if nerr := x.normalizeClient(email); nerr != nil {
			return fmt.Errorf("挂载客户端 %s 失败: %w", email, err)
		}
		if err := x.attachOnce(email, inboundID); err != nil {
			return err
		}
	}
	return nil
}

// attachOnce 调一次面板的 attach 接口。
func (x *XUI) attachOnce(email string, inboundID int) error {
	body, err := json.Marshal(map[string]any{"inboundIds": []int{inboundID}})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/panel/api/clients/%s/attach", x.base(), url.PathEscape(email))
	raw, err := x.jsonRequest(http.MethodPost, endpoint, body)
	if err != nil {
		return err
	}

	var envelope struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("解析 attach 响应失败: %s", strings.TrimSpace(string(raw)))
	}
	if !envelope.Success {
		return fmt.Errorf("挂载客户端 %s 失败: %s", email, envelope.Msg)
	}
	return nil
}

// normalizeClient 用一次空更新让面板把老格式的客户端记录补全。
func (x *XUI) normalizeClient(email string) error {
	body, err := json.Marshal(map[string]any{"email": email})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/panel/api/clients/update/%s", x.base(), url.PathEscape(email))
	raw, err := x.jsonRequest(http.MethodPost, endpoint, body)
	if err != nil {
		return err
	}
	var envelope struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("解析 update 响应失败: %s", strings.TrimSpace(string(raw)))
	}
	if !envelope.Success {
		return fmt.Errorf("%s", envelope.Msg)
	}
	return nil
}

func isDuplicateEmail(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Duplicate email")
}

// clientEmails 取出模板入站上所有客户端的 email，用于 attach。
func clientEmails(tpl map[string]any) ([]string, error) {
	settings, err := asObject(tpl["settings"])
	if err != nil {
		return nil, fmt.Errorf("解析模板 settings 失败: %w", err)
	}
	clients, _ := settings["clients"].([]any)
	out := []string{}
	for _, c := range clients {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if email, _ := cm["email"].(string); email != "" {
			out = append(out, email)
		}
	}
	return out, nil
}

// InboundDetail 取一个入站的详情，含客户端与分享链接。
// 分享链接里面板会写 localhost，这里换成实际可连的地址。
func (x *XUI) InboundDetail(id int, publicHost string) (*InboundDetail, error) {
	raw, err := x.rawInbound(id)
	if err != nil {
		return nil, err
	}

	settings, err := asObject(raw["settings"])
	if err != nil {
		return nil, fmt.Errorf("解析 settings 失败: %w", err)
	}
	stream, _ := asObject(raw["streamSettings"])
	if stream["security"] == "tls" {
		settings, _ := asObject(stream["tlsSettings"])
		name, _ := settings["serverName"].(string)
		publicHost = publishedTLSHost(name, publicHost)
	}

	bound, err := x.boundInbounds()
	if err != nil {
		return nil, err
	}

	streamJSON, _ := json.Marshal(raw["streamSettings"])
	port := int(toFloat(raw["port"]))
	apiTag, _ := raw["tag"].(string)
	tag := resolvedInboundTag(apiTag, port, streamJSON)

	detail := &InboundDetail{
		Inbound: Inbound{
			ID:       id,
			Port:     port,
			Protocol: fmt.Sprint(raw["protocol"]),
			Remark:   fmt.Sprint(raw["remark"]),
			Enable:   raw["enable"] == true,
			Tag:      tag,
			BoundTo:  bound[tag],
		},
		Listen: fmt.Sprint(orEmpty(raw["listen"])),
	}
	if stream != nil {
		detail.Network = fmt.Sprint(orEmpty(stream["network"]))
		detail.TLS = fmt.Sprint(orEmpty(stream["security"]))
	}

	clients, _ := settings["clients"].([]any)
	for _, c := range clients {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		info := ClientInfo{
			Email:  fmt.Sprint(orEmpty(cm["email"])),
			ID:     fmt.Sprint(orEmpty(cm["id"])),
			Enable: cm["enable"] != false,
		}
		detail.Clients = append(detail.Clients, info)

		if links, err := x.clientLinks(info.Email); err == nil {
			for _, l := range links {
				if fixed, ok := linkForPort(l, port, publicHost); ok {
					detail.Links = append(detail.Links, fixed)
				}
			}
		}
	}
	return detail, nil
}

// linkForPort 从一批分享链接里挑出属于指定端口的那条，并把面板写的
// localhost 换成实际可连的地址。
//
// VMess 已移除：vmess:// 链接不再匹配、也不再修正，直接返回不匹配。
func linkForPort(link string, port int, publicHost string) (string, bool) {
	if strings.HasPrefix(link, "vmess://") {
		return "", false
	}
	if strings.Contains(link, fmt.Sprintf(":%d?", port)) || strings.Contains(link, fmt.Sprintf(":%d#", port)) {
		return strings.Replace(link, "@localhost:", "@"+publicHost+":", 1), true
	}
	return "", false
}

// clientLinks 取某个客户端在所有入站上的分享链接。
func (x *XUI) clientLinks(email string) ([]string, error) {
	obj, err := x.get("panel/api/clients/links/" + url.PathEscape(email))
	if err != nil {
		return nil, err
	}
	var links []string
	if err := json.Unmarshal(obj, &links); err != nil {
		return nil, err
	}
	return links, nil
}

// InboundLinks 批量取多个入站的分享链接，用于一次性导出。
func (x *XUI) InboundLinks(ids []int, publicHost string) ([]string, error) {
	var out []string
	for _, id := range ids {
		detail, err := x.InboundDetail(id, publicHost)
		if err != nil {
			return out, err
		}
		out = append(out, detail.Links...)
	}
	return out, nil
}

// DeleteInbounds 删除入站，并顺手清掉指向它们的 fanout 路由规则。
// 面板的 del 只动 inbounds，残留的规则会让后续绑定读到不存在的入站标签。
func (x *XUI) DeleteInbounds(ids []int, tunnels []*Tunnel) error {
	for _, id := range ids {
		if _, err := x.post(fmt.Sprintf("panel/api/inbounds/del/%d", id), nil); err != nil {
			return fmt.Errorf("删除入站 %d 失败: %w", id, err)
		}
	}

	setting, testURL, err := x.loadXray()
	if err != nil {
		return err
	}
	x.syncOutbounds(setting, tunnels)

	remain, err := x.Inbounds(nil)
	if err != nil {
		return err
	}
	alive := map[string]bool{}
	for _, ib := range remain {
		alive[ib.Tag] = true
	}

	routing, _ := setting["routing"].(map[string]any)
	if routing == nil {
		routing = map[string]any{}
	}
	rules, _ := routing["rules"].([]any)
	cleaned := make([]any, 0, len(rules))
	for _, r := range rules {
		m, ok := r.(map[string]any)
		if !ok {
			cleaned = append(cleaned, r)
			continue
		}
		outTag, _ := m["outboundTag"].(string)
		if !strings.HasPrefix(outTag, xuiTagPrefix) {
			cleaned = append(cleaned, r)
			continue
		}
		kept := []any{}
		for _, it := range toStringSlice(m["inboundTag"]) {
			if alive[it] {
				kept = append(kept, it)
			}
		}
		if len(kept) > 0 {
			m["inboundTag"] = kept
			cleaned = append(cleaned, m)
		}
	}
	routing["rules"] = cleaned
	setting["routing"] = routing
	return x.saveXray(setting, testURL)
}

// Rebind 把原本绑到 oldHost 的入站改绑到新节点上。
// 隧道换节点后出站 tag 会变，需要同步路由规则。
func (x *XUI) Rebind(oldHost string, target *Tunnel, tunnels []*Tunnel) error {
	list, err := x.Inbounds(nil)
	if err != nil {
		return err
	}
	oldTag := sanitizeTag(oldHost)
	newLabel := exitLabel(target)
	for _, ib := range list {
		if ib.BoundTo != oldTag {
			continue
		}
		if err := x.Bind(ib.Tag, target.Node.HostName, tunnels); err != nil {
			return err
		}
		// 备注里带着旧出口的地区和 IP 尾段，换了节点要跟着改，否则名不副实
		if renamed := renameExitLabel(ib.Remark, newLabel); renamed != ib.Remark {
			if err := x.renameInbound(ib.ID, renamed); err != nil {
				return err
			}
		}
	}
	return nil
}

// renameExitLabel 在换节点之后把别名改成新出口的。
//
// 只改 fanout 自己起的名字（开头是国旗那种）。以前是按 "-" 切段替换末两段，
// 既会把用户自己的备注切坏，又会在反复复制时叠成 "a-JP-243-VN-165" 这种。
// 现在整体替换，用户手工改过的名字一律不碰。
func renameExitLabel(remark, newLabel string) string {
	if newLabel == "" || !isGeneratedLabel(remark) {
		return remark
	}
	return newLabel
}

// inboundPayload 把面板返回的原始入站转成 update 接口要的形状。
// 面板的 update 是整体覆盖，没带上的字段会被清掉，所以要原样回填。
func inboundPayload(raw map[string]any) map[string]any {
	return map[string]any{
		"enable":         raw["enable"],
		"remark":         fmt.Sprint(orEmpty(raw["remark"])),
		"listen":         fmt.Sprint(orEmpty(raw["listen"])),
		"port":           int(toFloat(raw["port"])),
		"protocol":       fmt.Sprint(raw["protocol"]),
		"expiryTime":     0,
		"total":          0,
		"settings":       mustJSONField(raw["settings"]),
		"streamSettings": mustJSONField(raw["streamSettings"]),
		"sniffing":       mustJSONField(raw["sniffing"]),
		"allocate":       mustJSON(map[string]any{}),
	}
}

// updateInboundRaw 读出入站、让 mutate 改 payload，再整体写回。
func (x *XUI) updateInboundRaw(id int, what string, mutate func(payload map[string]any, raw map[string]any) error) error {
	raw, err := x.rawInbound(id)
	if err != nil {
		return err
	}
	payload := inboundPayload(raw)
	if mutate != nil {
		if err := mutate(payload, raw); err != nil {
			return err
		}
	}
	return x.postJSON(fmt.Sprintf("panel/api/inbounds/update/%d", id), payload, what)
}

// renameInbound 只改备注，其余配置原样写回。
func (x *XUI) renameInbound(id int, remark string) error {
	return x.updateInboundRaw(id, "改名", func(p, _ map[string]any) error {
		p["remark"] = remark
		return nil
	})
}

// UpdateInbound 改端口、备注与启停，其余配置原样写回。
//
// 改端口会同时改掉 inboundTag（面板用 in-<端口>-<网络> 命名），
// 所以绑定关系要跟着迁移，否则路由规则会指向一个不存在的入站。
func (x *XUI) UpdateInbound(id int, patch InboundPatch, tunnels []*Tunnel) error {
	if patch.Port != nil {
		used, err := x.usedPorts()
		if err != nil {
			return err
		}
		cur, err := x.rawInbound(id)
		if err != nil {
			return err
		}
		if p := *patch.Port; p != int(toFloat(cur["port"])) && used[p] {
			return fmt.Errorf("端口 %d 已被别的入站占用", p)
		}
	}

	// 改端口前记下旧 tag 与它的绑定，改完再按新 tag 绑回去
	var oldTag, boundTo string
	if patch.Port != nil {
		list, err := x.Inbounds(nil)
		if err != nil {
			return err
		}
		for _, ib := range list {
			if ib.ID == id {
				oldTag, boundTo = ib.Tag, ib.BoundTo
				break
			}
		}
	}

	if err := x.updateInboundRaw(id, "改入站", func(p, _ map[string]any) error {
		if patch.Port != nil {
			p["port"] = *patch.Port
		}
		if patch.Remark != nil {
			p["remark"] = *patch.Remark
		}
		if patch.Enable != nil {
			p["enable"] = *patch.Enable
		}
		return nil
	}); err != nil {
		return err
	}

	if oldTag == "" || boundTo == "" {
		return nil
	}
	// 端口变了 tag 也变了，把绑定迁到新 tag 上
	list, err := x.Inbounds(nil)
	if err != nil {
		return err
	}
	for _, ib := range list {
		if ib.ID != id || ib.Tag == oldTag {
			continue
		}
		var host string
		for _, t := range tunnels {
			if sanitizeTag(t.Node.HostName) == boundTo {
				host = t.Node.HostName
				break
			}
		}
		if host == "" {
			return nil
		}
		return x.Bind(ib.Tag, host, tunnels)
	}
	return nil
}

// AddClient 给入站加一个客户端。
func (x *XUI) AddClient(id int, email string, tunnels []*Tunnel) error {
	raw, err := x.rawInbound(id)
	if err != nil {
		return err
	}
	proto := fmt.Sprint(raw["protocol"])
	if email == "" {
		email = fmt.Sprintf("%s-%d-%s", proto, int(toFloat(raw["port"])), randomHex(3))
	}
	return x.updateInboundRaw(id, "加客户端", func(p, raw map[string]any) error {
		settings, err := asObject(raw["settings"])
		if err != nil {
			return fmt.Errorf("解析 settings 失败: %w", err)
		}
		clients, _ := settings["clients"].([]any)
		for _, c := range clients {
			if cm, ok := c.(map[string]any); ok && fmt.Sprint(orEmpty(cm["email"])) == email {
				return fmt.Errorf("客户端 %s 已存在", email)
			}
		}
		settings["clients"] = append(clients, newClientEntry(proto, email))
		p["settings"] = mustJSON(settings)
		return nil
	})
}

// DeleteClient 摘掉入站上的一个客户端。
func (x *XUI) DeleteClient(id int, email string, tunnels []*Tunnel) error {
	return x.updateInboundRaw(id, "删客户端", func(p, raw map[string]any) error {
		settings, err := asObject(raw["settings"])
		if err != nil {
			return fmt.Errorf("解析 settings 失败: %w", err)
		}
		clients, _ := settings["clients"].([]any)
		kept := make([]any, 0, len(clients))
		for _, c := range clients {
			if cm, ok := c.(map[string]any); ok && fmt.Sprint(orEmpty(cm["email"])) == email {
				continue
			}
			kept = append(kept, c)
		}
		if len(kept) == len(clients) {
			return fmt.Errorf("客户端 %s 不存在", email)
		}
		if len(kept) == 0 {
			return fmt.Errorf("这是最后一个客户端，删掉入站就没人能连了")
		}
		settings["clients"] = kept
		p["settings"] = mustJSON(settings)
		return nil
	})
}

// ResetClient 换掉客户端凭据，已分发的旧链接随即失效。
func (x *XUI) ResetClient(id int, email string, tunnels []*Tunnel) error {
	return x.updateInboundRaw(id, "重置凭据", func(p, raw map[string]any) error {
		proto := fmt.Sprint(raw["protocol"])
		settings, err := asObject(raw["settings"])
		if err != nil {
			return fmt.Errorf("解析 settings 失败: %w", err)
		}
		clients, _ := settings["clients"].([]any)
		found := false
		for _, c := range clients {
			cm, ok := c.(map[string]any)
			if !ok || fmt.Sprint(orEmpty(cm["email"])) != email {
				continue
			}
			found = true
			if proto == "trojan" {
				cm["password"] = randomHex(8)
			} else {
				cm["id"] = newUUID()
			}
		}
		if !found {
			return fmt.Errorf("客户端 %s 不存在", email)
		}
		settings["clients"] = clients
		p["settings"] = mustJSON(settings)
		return nil
	})
}

// newClientEntry 按协议造一个新客户端条目。
func newClientEntry(proto, email string) map[string]any {
	// 字段与面板自己生成的客户端保持一致：tgId 是数字（给字符串面板会直接报
	// json unmarshal 错），subId 留空由面板按需分配。
	c := map[string]any{
		"email": email, "enable": true, "comment": "", "security": "",
		"expiryTime": 0, "totalGB": 0, "limitIp": 0,
		"tgId": 0, "subId": "", "reset": 0,
	}
	if proto == "trojan" {
		c["password"] = randomHex(8)
	} else {
		c["id"] = newUUID()
	}
	if proto == "vless" {
		c["flow"] = ""
	}
	return c
}

// mustJSONField 兼容字段是对象或已编码字符串两种情况，统一输出字符串。
func mustJSONField(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return mustJSON(v)
}

// isAllDigits 判断 tag 后缀是不是纯数字（早期用槽位号命名出站留下的遗留格式）。
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// OnTunnelsChanged 对 3x-ui 是空操作：出站在 Bind/CloneToTunnels 里已经顺带
// 同步过，这里再写一次只会多重启一遍面板的 Xray，把已有连接打断。
func (x *XUI) OnTunnelsChanged(tunnels []*Tunnel) error { return nil }

// Close 对 3x-ui 是空操作：Xray 由面板自己管，不该被 fanout 停掉。
func (x *XUI) Close() {}

// ResyncOutbound 重写某条隧道对应的出站配置。
// 用于隧道原地重连（节点名没变）后刷新端口等信息。
func (x *XUI) ResyncOutbound(t *Tunnel, tunnels []*Tunnel) error {
	setting, testURL, err := x.loadXray()
	if err != nil {
		return err
	}
	x.syncOutbounds(setting, tunnels)
	return x.saveXray(setting, testURL)
}

// forceIPv4 让直连类出站只走 IPv4。
//
// 隧道内没有 IPv6，但没被路由规则匹配上的流量会走 direct 出站直连；
// 母机有全局 IPv6 时这部分会从 IPv6 出去，暴露服务器真实地址。
func forceIPv4(outbound map[string]any) {
	if proto, _ := outbound["protocol"].(string); proto != "freedom" {
		return
	}
	settings, _ := outbound["settings"].(map[string]any)
	if settings == nil {
		settings = map[string]any{}
		outbound["settings"] = settings
	}
	settings["domainStrategy"] = "UseIPv4"
}

// xuiRunning 判断 3x-ui 服务是否在跑。
//
// Alpine 这类发行版用 OpenRC 而不是 systemd，只查 systemctl 会误判成"没装"，
// 于是装了面板也会退回自建模式，两个 Xray 抢端口。
func xuiRunning() bool {
	if exec.Command("systemctl", "is-active", "--quiet", "x-ui").Run() == nil {
		return true
	}
	if exec.Command("rc-service", "x-ui", "status").Run() == nil {
		return true
	}
	return false
}

// CreateInbound 通过面板的 inbounds/add API 新建一个入站。
//
// 走 API 而不是直接写库：面板会自己维护 tag、客户端关联和分享链接，
// fanout 插手它的 sqlite 只会两边打架。载荷字段照面板自己生成的入站抄，
// settings/streamSettings/sniffing 要编码成字符串，这是面板 API 的要求。
func (x *XUI) CreateInbound(spec NewInboundSpec, tunnels []*Tunnel) (*CreatedInbound, error) {
	// 3x-ui 走的是 Xray 入站，Xray 没有 Hysteria2/TUIC 入站协议，
	// 在这里建只会得到面板也认不出的配置，直接拦住。
	if isRelayProtocol(strings.ToLower(strings.TrimSpace(spec.Protocol))) {
		return nil, fmt.Errorf("%s 请在自建 sing-box 模式下创建，3x-ui 模式不支持", spec.Protocol)
	}
	used, err := x.usedPorts()
	if err != nil {
		return nil, err
	}
	ns, err := normalizeInboundSpec(spec, used)
	if err != nil {
		return nil, err
	}

	// 借用自建模式那套入站描述来生成 streamSettings：TLS 自签证书、
	// REALITY 密钥的生成逻辑两种后端完全一样，没必要写第二份。
	ib := &nativeInbound{
		Port:     ns.Port,
		Protocol: ns.Protocol,
		Network:  ns.Network,
		Path:     ns.Path,
		Host:     ns.Host,
		Security: ns.Security,
		Remark:   ns.Remark,
		Enable:   true,
	}
	switch ns.Security {
	case "tls":
		conf, err := buildTLS(x.workDir, spec)
		if err != nil {
			return nil, err
		}
		ib.TLS = conf
	case "reality":
		conf, err := generatedReality(spec)
		if err != nil {
			return nil, err
		}
		ib.Reality = conf
	}

	client := newClientEntry(ns.Protocol, fmt.Sprintf("%s-%d", ns.Protocol, ns.Port))
	if ns.Protocol == "vless" {
		client["flow"] = ns.Flow
	}
	settings := map[string]any{
		"clients":   []any{client},
		"fallbacks": []any{},
	}
	if ns.Protocol == "vless" {
		settings["decryption"] = "none"
	}

	payload := map[string]any{
		"enable":         true,
		"remark":         ns.Remark,
		"listen":         "",
		"port":           ns.Port,
		"protocol":       ns.Protocol,
		"expiryTime":     0,
		"total":          0,
		"settings":       mustJSON(settings),
		"streamSettings": mustJSON(xuiStreamSettings(ib)),
		"sniffing":       mustJSON(map[string]any{"enabled": true, "destOverride": []any{"http", "tls"}}),
		"allocate":       mustJSON(map[string]any{}),
	}

	id, err := x.addInbound(payload)
	if err != nil {
		return nil, fmt.Errorf("面板新建入站失败: %w", err)
	}
	return &CreatedInbound{
		ID:       id,
		Port:     ns.Port,
		Protocol: ns.Protocol,
		Remark:   ns.Remark,
		Network:  ns.Network,
		Security: ns.Security,
	}, nil
}

// xuiStreamSettings 在自建模式的 streamSettings 基础上补面板要的字段。
//
// 面板生成分享链接时要读 realitySettings.settings 里的 publicKey / fingerprint，
// Xray 自己不用这些，但缺了面板给出的链接客户端连不上。
func xuiStreamSettings(ib *nativeInbound) map[string]any {
	stream := streamSettingsJSON(ib)
	if ib.securityOrNone() == "reality" && ib.Reality != nil {
		r, _ := stream["realitySettings"].(map[string]any)
		if r != nil {
			r["show"] = false
			r["xver"] = 0
			r["settings"] = map[string]any{
				"publicKey":   ib.Reality.PublicKey,
				"fingerprint": ib.Reality.Fingerprint,
				"spiderX":     "/",
			}
		}
	}
	return stream
}

// streamSettingsJSON 生成 Xray 格式的传输层配置：网络类型 + 安全层。
//
// 只给 3x-ui 接管模式用：面板自己的 Xray 读这份 streamSettings，
// 自建 sing-box 模式不用它（见 buildSingBoxConfig）。
func streamSettingsJSON(ib *nativeInbound) map[string]any {
	network := ib.netOrTCP()
	stream := map[string]any{"network": network, "security": ib.securityOrNone()}

	path := ib.Path
	if path == "" {
		path = "/"
	}
	switch network {
	case "ws":
		ws := map[string]any{"path": path}
		if ib.Host != "" {
			ws["host"] = ib.Host
		}
		stream["wsSettings"] = ws
	case "httpupgrade":
		hu := map[string]any{"path": path}
		if ib.Host != "" {
			hu["host"] = ib.Host
		}
		stream["httpupgradeSettings"] = hu
	case "xhttp":
		xh := map[string]any{"path": path, "mode": "auto"}
		if ib.Host != "" {
			xh["host"] = ib.Host
		}
		stream["xhttpSettings"] = xh
	case "grpc":
		// gRPC 没有 path，用 serviceName 区分；沿用 Path 字段少一个概念
		name := strings.TrimPrefix(ib.Path, "/")
		stream["grpcSettings"] = map[string]any{"serviceName": name}
	}

	switch ib.securityOrNone() {
	case "tls":
		if ib.TLS != nil {
			t := map[string]any{
				"certificates": []any{map[string]any{
					"certificateFile": ib.TLS.CertFile,
					"keyFile":         ib.TLS.KeyFile,
				}},
			}
			if ib.TLS.ServerName != "" {
				t["serverName"] = ib.TLS.ServerName
			}
			stream["tlsSettings"] = t
		}
	case "reality":
		if ib.Reality != nil {
			r := map[string]any{
				"dest":        ib.Reality.Dest,
				"serverNames": toAnySlice(ib.Reality.ServerNames),
				"privateKey":  ib.Reality.PrivateKey,
				"shortIds":    toAnySlice(ib.Reality.ShortIDs),
			}
			stream["realitySettings"] = r
		}
	}
	return stream
}

func toAnySlice(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		out = append(out, s)
	}
	return out
}

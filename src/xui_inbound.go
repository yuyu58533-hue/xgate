package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Inbounds 列出面板里已有的入站。
func (x *XUI) Inbounds(live map[string]bool) ([]Inbound, error) {
	obj, err := x.get("panel/api/inbounds/list")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID       int             `json:"id"`
		Port     int             `json:"port"`
		Protocol string          `json:"protocol"`
		Remark   string          `json:"remark"`
		Enable   bool            `json:"enable"`
		Tag      string          `json:"tag"`
		Stream   json.RawMessage `json:"streamSettings"`
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(obj, &raw); err != nil {
		return nil, fmt.Errorf("解析入站列表失败: %w", err)
	}

	bound, err := x.boundInbounds()
	if err != nil {
		return nil, err
	}

	out := make([]Inbound, 0, len(raw))
	for _, r := range raw {
		// 3x-ui persists the authoritative Xray tag and returns it in this API.
		// Do not reconstruct it from the transport: recent 3x-ui versions may
		// keep a "-tcp" tag for WebSocket inbounds, so reconstruction produces
		// a routing rule that can never match the running Xray inbound.
		tag := resolvedInboundTag(r.Tag, r.Port, r.Stream)
		out = append(out, Inbound{
			Stack: inboundStackJSON(r.Protocol, r.Stream, r.Settings),
			ID:    r.ID, Port: r.Port, Protocol: r.Protocol,
			Remark: r.Remark, Enable: r.Enable,
			Tag: tag, BoundTo: bound[tag], BoundUp: live[bound[tag]],
		})
	}
	return out, nil
}

// inboundTag 复原 3x-ui 给入站生成的 Xray tag，格式是 in-<端口>-<网络>。
// streamSettings 在不同接口下有时是 JSON 对象、有时是被编码过的字符串。
func inboundTag(port int, streamSettings json.RawMessage) string {
	network := "tcp"
	if len(streamSettings) > 0 {
		raw := streamSettings
		var asString string
		if json.Unmarshal(raw, &asString) == nil {
			raw = json.RawMessage(asString)
		}
		var st struct {
			Network string `json:"network"`
		}
		if json.Unmarshal(raw, &st) == nil && st.Network != "" {
			network = st.Network
		}
	}
	return fmt.Sprintf("in-%d-%s", port, network)
}

// resolvedInboundTag uses the authoritative tag returned by 3x-ui and only
// reconstructs it for compatibility with older API responses that omit tag.
func resolvedInboundTag(apiTag string, port int, streamSettings json.RawMessage) string {
	if apiTag != "" {
		return apiTag
	}
	return inboundTag(port, streamSettings)
}

// tunnelTag 用节点主机名而非槽位号做标识：槽位在 fanout 重启后会重新分配，
// 用它做 tag 会让已有的入站绑定悄悄串到别的节点上。
func tunnelTag(t *Tunnel) string {
	return xuiTagPrefix + sanitizeTag(t.Node.HostName)
}

// sanitizeTag 把主机名收敛成安全的 tag 片段。
func sanitizeTag(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// boundInbounds 返回 inboundTag -> 隧道槽位 的当前绑定关系。
func (x *XUI) boundInbounds() (map[string]string, error) {
	setting, _, err := x.loadXray()
	if err != nil {
		return nil, err
	}
	bound := map[string]string{}
	routing, _ := setting["routing"].(map[string]any)
	if routing == nil {
		return bound, nil
	}
	rules, _ := routing["rules"].([]any)
	for _, r := range rules {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := m["outboundTag"].(string)
		if !strings.HasPrefix(tag, xuiTagPrefix) {
			continue
		}
		host := strings.TrimPrefix(tag, xuiTagPrefix)
		// 早期版本用槽位号做 tag，这类规则在重启后必然指向错误的节点，直接忽略
		if isAllDigits(host) {
			continue
		}
		for _, it := range toStringSlice(m["inboundTag"]) {
			bound[it] = host
		}
	}
	return bound, nil
}

func toStringSlice(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

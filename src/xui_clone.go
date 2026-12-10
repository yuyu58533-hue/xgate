package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// CloneToTunnels 以某个入站为模板，为每条指定隧道复制一个入站并绑定到对应出口。
//
// 复制时必须换掉端口、备注，以及客户端的 id/email —— 这些在面板里要求唯一。
// 返回新建入站的端口列表。
func (x *XUI) CloneToTunnels(templateID int, hosts []string, tunnels []*Tunnel) ([]int, error) {
	raw, err := x.rawInbound(templateID)
	if err != nil {
		return nil, err
	}

	byHost := map[string]*Tunnel{}
	for _, t := range tunnels {
		byHost[t.Node.HostName] = t
	}

	used, err := x.usedPorts()
	if err != nil {
		return nil, err
	}

	emails, err := clientEmails(raw)
	if err != nil {
		return nil, err
	}

	// 别名撞了客户端会丢节点，先把面板里已有的备注收进来避让
	takenRemarks := map[string]bool{}
	if list, lerr := x.Inbounds(nil); lerr == nil {
		for _, ib := range list {
			takenRemarks[strings.TrimSpace(ib.Remark)] = true
		}
	}

	created := []int{}
	for _, host := range hosts {
		t := byHost[host]
		if t == nil || t.Status != "up" {
			continue
		}

		port, err := freeRandomPort(used)
		if err != nil {
			return created, err
		}
		used[port] = true

		clone, err := cloneInboundPayload(raw, port, t)
		if err != nil {
			return created, err
		}
		if remark, ok := clone["remark"].(string); ok {
			unique := uniqueRemark(remark, takenRemarks)
			clone["remark"] = unique
			takenRemarks[unique] = true
		}
		newID, err := x.addInbound(clone)
		if err != nil {
			return created, fmt.Errorf("复制到端口 %d 失败: %w", port, err)
		}
		if len(emails) > 0 {
			if err := x.attachClients(emails, newID); err != nil {
				return created, err
			}
		}
		created = append(created, port)

		// Read the tag assigned by 3x-ui instead of guessing it from the
		// template transport. This matters for WS inbounds whose persisted tag
		// may still use the "tcp" suffix.
		newRaw, err := x.rawInbound(newID)
		if err != nil {
			return created, fmt.Errorf("读取端口 %d 的入站标签失败: %w", port, err)
		}
		newTag, _ := newRaw["tag"].(string)
		if newTag == "" {
			newTag = inboundTagOf(port, raw)
		}
		if err := x.Bind(newTag, t.Node.HostName, tunnels); err != nil {
			return created, fmt.Errorf("端口 %d 绑定失败: %w", port, err)
		}
	}
	return created, nil
}

// rawInbound 取回某个入站的原始 JSON，用作复制模板。
func (x *XUI) rawInbound(id int) (map[string]any, error) {
	obj, err := x.get("panel/api/inbounds/list")
	if err != nil {
		return nil, err
	}
	var list []map[string]any
	if err := json.Unmarshal(obj, &list); err != nil {
		return nil, fmt.Errorf("解析入站列表失败: %w", err)
	}
	for _, m := range list {
		if int(toFloat(m["id"])) == id {
			return m, nil
		}
	}
	return nil, fmt.Errorf("入站 %d 不存在", id)
}

func toFloat(v any) float64 {
	f, _ := v.(float64)
	return f
}

// usedPorts 收集面板里已占用的入站端口。
func (x *XUI) usedPorts() (map[int]bool, error) {
	list, err := x.Inbounds(nil)
	if err != nil {
		return nil, err
	}
	used := map[int]bool{}
	for _, ib := range list {
		used[ib.Port] = true
	}
	return used, nil
}

func inboundTagOf(port int, template map[string]any) string {
	stream, _ := json.Marshal(template["streamSettings"])
	return inboundTag(port, stream)
}

// cloneInboundPayload 按模板构造一个新入站的提交体。
func cloneInboundPayload(tpl map[string]any, port int, t *Tunnel) (map[string]any, error) {
	settings, err := asObject(tpl["settings"])
	if err != nil {
		return nil, fmt.Errorf("解析模板 settings 失败: %w", err)
	}

	label := exitLabel(t)

	// 客户端不重新生成：建成空入站后用 attach 把模板的客户端挂过来，
	// 这样同一套 UUID 能走所有出口，客户端那边只改端口即可。
	settings["clients"] = []any{}

	stream, err := asObject(tpl["streamSettings"])
	if err != nil {
		return nil, fmt.Errorf("解析模板 streamSettings 失败: %w", err)
	}
	sniff, err := asObject(tpl["sniffing"])
	if err != nil {
		sniff = map[string]any{"enabled": true, "destOverride": []any{"http", "tls"}}
	}

	return map[string]any{
		"enable":         true,
		"remark":         label,
		"listen":         fmt.Sprint(orEmpty(tpl["listen"])),
		"port":           port,
		"protocol":       fmt.Sprint(tpl["protocol"]),
		"expiryTime":     0,
		"total":          0,
		"settings":       mustJSON(settings),
		"streamSettings": mustJSON(stream),
		"sniffing":       mustJSON(sniff),
		"allocate":       mustJSON(map[string]any{}),
	}, nil
}

// exitLabel 给复制出来的入站起个好认的名字：国旗 + 中文国名 + 出口 IP 末段。
// 同一地区可能有多条隧道，带上末段才能区分。
func exitLabel(t *Tunnel) string {
	place := nodeLabel(t.Node)

	suffix := t.Node.HostName
	if t.ExitIP != "" {
		if i := strings.LastIndex(t.ExitIP, "."); i >= 0 {
			suffix = t.ExitIP[i+1:]
		} else {
			suffix = t.ExitIP
		}
	}

	if place == "" {
		return suffix
	}
	// 末段留着做区分：同一个国家可能开好几条出口，名字重了客户端会认不清，
	// mihomo 那边甚至直接要求节点名唯一
	return place + " " + suffix
}

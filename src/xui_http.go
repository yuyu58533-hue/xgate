package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// post 调用面板 API。v3.5.0 里 Bearer token 只对 /panel/api/ 前缀生效。
func (x *XUI) post(path string, form url.Values) ([]byte, error) {
	return x.call(http.MethodPost, path, form)
}

// get 调用面板的只读 API。inbounds/list 是 GET。
func (x *XUI) get(path string) ([]byte, error) {
	return x.call(http.MethodGet, path, nil)
}

func (x *XUI) call(method, path string, form url.Values) ([]byte, error) {
	endpoint := fmt.Sprintf("%s/%s", x.base(), strings.TrimPrefix(path, "/"))

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := x.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("调用 %s 失败: %w", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("调用 %s 返回 HTTP %d", path, resp.StatusCode)
	}

	var envelope struct {
		Success bool            `json:"success"`
		Msg     string          `json:"msg"`
		Obj     json.RawMessage `json:"obj"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("解析 %s 响应失败: %w", path, err)
	}
	if !envelope.Success {
		return nil, fmt.Errorf("面板返回失败: %s", envelope.Msg)
	}
	return envelope.Obj, nil
}

// loadXray 读取当前 Xray 配置模板。
func (x *XUI) loadXray() (map[string]any, string, error) {
	obj, err := x.post("panel/api/xray/", nil)
	if err != nil {
		return nil, "", err
	}

	// obj 是被再次编码成字符串的 JSON
	var inner string
	if err := json.Unmarshal(obj, &inner); err != nil {
		return nil, "", fmt.Errorf("解析 Xray 配置外层失败: %w", err)
	}
	var cfg xrayConfig
	if err := json.Unmarshal([]byte(inner), &cfg); err != nil {
		return nil, "", fmt.Errorf("解析 Xray 配置失败: %w", err)
	}

	var setting map[string]any
	if err := json.Unmarshal(cfg.XraySetting, &setting); err != nil {
		return nil, "", fmt.Errorf("解析 xraySetting 失败: %w", err)
	}
	return setting, cfg.OutboundTestURL, nil
}

// saveXray 写回 Xray 配置模板并让面板重启 Xray。
func (x *XUI) saveXray(setting map[string]any, testURL string) error {
	blob, err := json.Marshal(setting)
	if err != nil {
		return err
	}
	form := url.Values{}
	form.Set("xraySetting", string(blob))
	if testURL != "" {
		form.Set("outboundTestUrl", testURL)
	}
	if _, err := x.post("panel/api/xray/update", form); err != nil {
		return err
	}

	// 只写模板不够：面板要重载 Xray 才会用新的 outbounds 与 routing 生成运行配置，
	// 否则路由改动看起来保存成功了，实际流量还按旧规则走。
	if _, err := x.post("panel/api/server/restartXrayService", nil); err != nil {
		return fmt.Errorf("配置已保存但重载 Xray 失败: %w", err)
	}
	return nil
}

// jsonRequest 发一个带 JSON 体的请求并读回响应。
func (x *XUI) jsonRequest(method, endpoint string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(method, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := x.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// postJSON 向面板发一个 JSON 体的请求，并解析它统一的 success/msg 信封。
// 面板的 inbounds/clients 写接口都收 JSON 而不是表单，所以不能走 x.call。
func (x *XUI) postJSON(path string, payload any, what string) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/%s", x.base(), strings.TrimPrefix(path, "/"))
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := x.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	blob, _ := io.ReadAll(resp.Body)
	var envelope struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(blob, &envelope); err != nil {
		return fmt.Errorf("解析%s响应失败: %s", what, strings.TrimSpace(string(blob)))
	}
	if !envelope.Success {
		return fmt.Errorf("%s失败: %s", what, envelope.Msg)
	}
	return nil
}

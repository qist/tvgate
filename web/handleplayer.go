package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/qist/tvgate/config"
	"gopkg.in/yaml.v3"
)

// handlePlayerConfig 获取当前播放器模块配置
func (h *ConfigHandler) handlePlayerConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	config.CfgMu.RLock()
	p := config.Cfg.Player
	config.CfgMu.RUnlock()
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"enabled":          p.Enabled,
		"subscription":     p.Subscription,
		"subscriptions":    p.Subscriptions, // 多订阅源（追加在 subscription 之后）
		"epg":              p.Epg,
		"epgs":             p.Epgs, // 多 EPG 来源（追加在 epg 之后，按序合并）
		"logo":             p.Logo,
		"logos":            p.Logos, // 多台标来源（追加在 logo 之后，对外台标接口缺失回退）
		"logo_dir":         p.LogoDir,
		"update_interval":  p.UpdateInterval.String(),
		"ua":               p.UA,
		"android_autoplay": p.AndroidAutoplay, // YAML 标记位原样透出（*bool：null=未配置）
	})
}

// handlePlayerConfigSave 保存播放器模块配置
func (h *ConfigHandler) handlePlayerConfigSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	var cfg map[string]interface{}
	if err := json.Unmarshal(body, &cfg); err != nil {
		http.Error(w, "解析JSON失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	configPath := *config.ConfigFilePath
	data, err := os.ReadFile(configPath)
	if err != nil {
		http.Error(w, "读取配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var fullNode yaml.Node
	if err := yaml.Unmarshal(data, &fullNode); err != nil {
		http.Error(w, "解析配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if fullNode.Kind == yaml.DocumentNode && len(fullNode.Content) > 0 {
		doc := fullNode.Content[0]
		if doc.Kind == yaml.MappingNode {
			found := false
			for i := 0; i < len(doc.Content); i += 2 {
				keyNode := doc.Content[i]
				if keyNode.Kind == yaml.ScalarNode && keyNode.Value == "player" {
					oldNode := doc.Content[i+1]
					newNode := buildPlayerNode(cfg)
					// 保留后台 UI 不编辑的键：android_autoplay（安卓客户端读取的标记位）与
					// subscriptions/epgs（多订阅源、多 EPG 来源，老版本后台不提交这些键）。
					// 重建 player 节点时原样带过去，避免后台保存把 YAML 里的这些键抹掉；
					// 仅当提交里没有该键时才回填，防止写入重复键。
					preservePlayerKeys := []string{"android_autoplay", "subscriptions", "epgs", "logos"}
					for _, key := range preservePlayerKeys {
						// 判定"提交里有没有这个键"，而不是"新节点里写没写"：
						// subscriptions 提交空数组时 buildPlayerNode 不写该键（等价于删除），
						// 若按新节点判定就会被旧值回填 → 用户清空不生效。
						if _, submitted := cfg[key]; submitted {
							continue
						}
						for j := 0; j+1 < len(oldNode.Content); j += 2 {
							if oldNode.Content[j].Kind == yaml.ScalarNode && oldNode.Content[j].Value == key {
								newNode.Content = append(newNode.Content, oldNode.Content[j], oldNode.Content[j+1])
								break
							}
						}
					}
					doc.Content[i+1] = newNode
					found = true
					break
				}
			}
			if !found {
				doc.Content = append(doc.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Value: "player"},
					buildPlayerNode(cfg))
			}
		}
	}

	saveAndResponse(w, configPath, &fullNode)
}

// buildPlayerNode 根据前端提交的配置构建 player YAML 节点
func buildPlayerNode(cfg map[string]interface{}) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	if v, ok := cfg["enabled"]; ok {
		val := "false"
		if e, ok := v.(bool); ok && e {
			val = "true"
		}
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "enabled"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: val})
	}
	if v, ok := cfg["subscription"]; ok {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s != "" {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "subscription"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: s})
		}
	}
	// subscriptions：多订阅源（一条一个源）。后台可能提交 JSON 数组或分隔字符串，统一归一化后写成 YAML 序列。
	if v, ok := cfg["subscriptions"]; ok {
		if items := playerSourceList(v); len(items) > 0 {
			seq := &yaml.Node{Kind: yaml.SequenceNode}
			for _, s := range items {
				seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: s})
			}
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "subscriptions"}, seq)
		}
	}
	if v, ok := cfg["epg"]; ok {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s != "" {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "epg"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: s})
		}
	}
	// epgs：多 EPG 来源（一条一个源）。与 subscriptions 同款归一化，写成 YAML 序列。
	if v, ok := cfg["epgs"]; ok {
		if items := playerSourceList(v); len(items) > 0 {
			seq := &yaml.Node{Kind: yaml.SequenceNode}
			for _, s := range items {
				seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: s})
			}
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "epgs"}, seq)
		}
	}
	if v, ok := cfg["logo"]; ok {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s != "" {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "logo"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: s})
		}
	}
	// logos：多台标来源（一条一个模板）。与 subscriptions/epgs 同款归一化，写成 YAML 序列。
	if v, ok := cfg["logos"]; ok {
		if items := playerSourceList(v); len(items) > 0 {
			seq := &yaml.Node{Kind: yaml.SequenceNode}
			for _, s := range items {
				seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: s})
			}
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "logos"}, seq)
		}
	}
	if v, ok := cfg["logo_dir"]; ok {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s != "" {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "logo_dir"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: s})
		}
	}
	if v, ok := cfg["update_interval"]; ok {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s != "" && s != "2h0m0s" && s != "0s" {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "update_interval"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: s})
		}
	}
	if v, ok := cfg["ua"]; ok {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s != "" {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "ua"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: s})
		}
	}
	// android_autoplay：YAML 标记位，安卓客户端读取后自行控制启动行为
	if v, ok := cfg["android_autoplay"]; ok {
		val := "false"
		if e, ok := v.(bool); ok && e {
			val = "true"
		}
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "android_autoplay"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: val})
	}
	return node
}

// playerSourceList 归一化多订阅源的提交值：JSON 数组（[]interface{} / []string）或
// 换行/逗号/分号/竖线分隔的字符串都接受；逐项 trim 去空，保持原序。
func playerSourceList(v interface{}) []string {
	var raw []string
	switch t := v.(type) {
	case []interface{}:
		for _, item := range t {
			raw = append(raw, fmt.Sprintf("%v", item))
		}
	case []string:
		raw = append(raw, t...)
	default:
		raw = strings.FieldsFunc(fmt.Sprintf("%v", v), func(r rune) bool {
			return r == '\n' || r == '\r' || r == ',' || r == ';' || r == '|'
		})
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

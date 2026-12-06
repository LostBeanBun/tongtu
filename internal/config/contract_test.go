package config

import (
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func usageDoc(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "USAGE.md"))
	if err != nil {
		t.Skipf("读不到 USAGE.md（%v），跳过（只在本仓库内有效）", err)
	}
	return string(raw)
}

func docSection(t *testing.T, doc, heading string) string {
	t.Helper()
	lines := strings.Split(doc, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == heading {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("USAGE.md 里找不到标题 %q", heading)
	}
	var b strings.Builder
	for _, l := range lines[start+1:] {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			break
		}
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

func docYamlBlock(t *testing.T, doc, heading string) string {
	t.Helper()
	sec := docSection(t, doc, heading)
	const open = "```yaml"
	i := strings.Index(sec, open)
	if i < 0 {
		t.Fatalf("%s 下没有 %s 代码块", heading, open)
	}
	rest := sec[i+len(open):]
	j := strings.Index(rest, "```")
	if j < 0 {
		t.Fatalf("%s 的 %s 代码块没有闭合", heading, open)
	}
	return rest[:j]
}

func TestContractConfigVersionPinned(t *testing.T) {
	if CurrentVersion != 5 {
		t.Errorf("CurrentVersion = %d，USAGE.md 契约承诺的是 5；"+
			"改配置版本属于破坏性变更，先改 USAGE.md「1.0 兼容性承诺」并抬 major", CurrentVersion)
	}
	doc := usageDoc(t)
	sec := docSection(t, doc, "### 1.0 兼容性承诺（从 1.0.0 起）")
	m := regexp.MustCompile("`version: (\\d+)`").FindStringSubmatch(sec)
	if m == nil {
		t.Error("USAGE.md 契约段里找不到 `version: N` 形式的承诺")
	} else if got, err := strconv.Atoi(m[1]); err != nil || got != CurrentVersion {
		t.Errorf("USAGE.md 契约段写的是 version: %s，代码里 CurrentVersion = %d", m[1], CurrentVersion)
	}
	var sample map[string]any
	if err := yaml.Unmarshal([]byte(docYamlBlock(t, doc, "## 6. 配置说明")), &sample); err != nil {
		t.Fatalf("USAGE.md 配置说明的 yaml 样例解析失败: %v", err)
	}
	got, ok := sample["version"].(int)
	if !ok {
		t.Fatalf("配置说明样例缺少 version 键（实际类型 %T）", sample["version"])
	}
	if got != CurrentVersion {
		t.Errorf("配置说明样例写的是 version: %d，代码里 CurrentVersion = %d", got, CurrentVersion)
	}
}

func TestContractConfigKeysMatchDocs(t *testing.T) {
	doc := usageDoc(t)
	var sample map[string]any
	if err := yaml.Unmarshal([]byte(docYamlBlock(t, doc, "## 6. 配置说明")), &sample); err != nil {
		t.Fatalf("配置说明的 yaml 样例解析失败: %v", err)
	}
	checkContractKeys(t, "config", sample, reflect.TypeOf(Config{}))
}

func checkContractKeys(t *testing.T, path string, doc any, st reflect.Type) {
	t.Helper()
	dm, ok := doc.(map[string]any)
	if !ok {
		t.Fatalf("%s: README 样例里应是映射，实际 %T", path, doc)
	}
	want := map[string]reflect.Type{}
	for i := 0; i < st.NumField(); i++ {
		f := st.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "-" {
			continue // 非持久化字段（UpgradedFrom）
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		want[name] = f.Type
	}
	for name := range want {
		if _, ok := dm[name]; !ok {
			t.Errorf("%s: USAGE.md「配置说明」缺键 %q（结构体有、样例没写——用户就不知道它存在）", path, name)
		}
	}
	for name := range dm {
		if _, ok := want[name]; !ok {
			t.Errorf("%s: USAGE.md「配置说明」多出键 %q（结构体已没有对应字段——"+
				"键改名或删除属于破坏性变更）", path, name)
		}
	}
	for name, ft := range want {
		if ft.Kind() != reflect.Struct {
			continue
		}
		sub, ok := dm[name]
		if !ok {
			continue // 上面已经报过缺键
		}
		checkContractKeys(t, path+"."+name, sub, ft)
	}
}

func TestContractUnknownKeysIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := "version: 5\n" +
		"listen: 127.0.0.1:19180\n" +
		"hosts: [example.com]\n" + // v5 已移除的键
		"future_key: whatever\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("未知键不该让加载失败（契约：未知键被忽略）: %v", err)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := yaml.Unmarshal(data, &saved); err != nil {
		t.Fatalf("保存后的配置解析失败: %v\n%s", err, data)
	}
	for _, k := range []string{"hosts", "future_key"} {
		if _, ok := saved[k]; ok {
			t.Errorf("保存后未知键 %q 应当丢失（契约写明会丢），实际还在:\n%s", k, data)
		}
	}
	if v, ok := saved["version"].(int); !ok || v != CurrentVersion {
		t.Errorf("保存后应保留 version: %d，实际 %v:\n%s", CurrentVersion, saved["version"], data)
	}
}

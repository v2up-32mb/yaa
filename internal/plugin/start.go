// Package plugin Start: 进程启动 + RPC 序列.
// docs/plugin/loader.md §3: Start 依次 exec/Dial/Handshake/Init/Ready.
package plugin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/v2up-32mb/yaa/pkg/pluginrpc"
)

// filteredPluginEnv 返回当前环境的子进程用副本, 去除敏感/不应回显的变量.
// docs/plugin/loader.md §3 + config-ref.md §3: 不包含 Secret 配置, 仅 Runtime 自身的环境传递.
// ponytail: 不禁白 ≤ 默认行为 = pass through, 但过滤 YAA_SECRET_*/YAA_PRIVATE_* 内部 prefix 防止泄漏.
func filteredPluginEnv() []string {
	env := os.Environ()
	var out []string
	for _, e := range env {
		// 跳过 YAA_SECRET_/YAA_PRIVATE_ 前缀, 防止 Secret 通过 env 直接传 plugin.
		if strings.HasPrefix(e, "YAA_SECRET_") || strings.HasPrefix(e, "YAA_PRIVATE_") {
			continue
		}
		out = append(out, e)
	}
	return out
}

// newStartupNonce 生成 32-byte crypto/rand 随机 nonce, base64.RawURLEncoding 编码.
// docs/plugin/loader.md §3 + interface.md §2: 长度 32 bytes.
func newStartupNonce(byteLen int) (string, error) {
	if byteLen <= 0 {
		byteLen = 32
	}
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("rand nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// validateDescriptor 校验 Manifest ID/protocol_version 和 entry 文件存在性.
func validateDescriptor(d PluginDescriptor, protocolVersion string) error {
	if protocolVersion == "" {
		protocolVersion = "1"
	}
	if d.Manifest.ProtocolVersion != protocolVersion {
		return fmt.Errorf("%w: manifest protocol %q != supported %q",
			ErrPluginProtocolIncompatible, d.Manifest.ProtocolVersion, protocolVersion)
	}
	if d.Manifest.ID == "" {
		return fmt.Errorf("%w: manifest ID empty", ErrPluginManifestInvalid)
	}
	info, err := os.Lstat(d.EntryPath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPluginEntryNotFound, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: not regular file", ErrPluginEntryNotFound)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: no execute permission", ErrPluginEntryNotFound)
	}
	return nil
}

// newRPCClientDialer 注入测试时的 dial fake (默认 = pluginrpc.DialContext+NewClient).
// ponytail: tests override 通过脚改设置 (loaded.l =...); 默认 l.dial = defaultDialPlugin
type dialerFunc func(ctx context.Context, endpoint string) (pluginRPCInterface, error)

var defaultDialPlugin dialerFunc = func(ctx context.Context, endpoint string) (pluginRPCInterface, error) {
	c, err := pluginrpc.NewClient(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	return newRPCAdapter(c), nil
}

// Start 启动 plugin 进程并完成 handshake/init/ready 序列.
// docs/plugin/loader.md §3 + checklist.md 行25-30.
// ctx 只覆盖 exec/Dial/Handshake/Init/Ready, cancel 不终止进程 (非 CommandContext).
func (l *Loader) Start(ctx context.Context, d PluginDescriptor, cfg map[string]any) (*RPCClient, error) {
	if err := validateDescriptor(d, l.protocolVersion); err != nil {
		return nil, err
	}
	// config_schema 校验 (非 nil 才校验)
	if d.Manifest.ConfigSchema != nil {
		if err := validateConfigSchema(d.Manifest.ConfigSchema, cfg); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrPluginConfigInvalid, err)
		}
	}

	// 分配 endpoint
	endpoint, cleanup, err := pluginrpc.AllocateLocalEndpoint(d.Manifest.ID)
	if err != nil {
		return nil, fmt.Errorf("allocate plugin endpoint: %w", err)
	}
	// nonce (32 bytes)
	nonce, err := newStartupNonce(32)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("generate plugin nonce: %w", err)
	}
	if ctx.Err() != nil {
		cleanup()
		return nil, ctx.Err()
	}

	// startup ctx 取消不应该终止进程; exec.Command (非 Context) 满足约束.
	cmd := exec.Command(d.EntryPath, "--yaa-plugin-endpoint", endpoint)
	cmd.Dir = filepath.Dir(d.EntryPath)
	cmd.Env = append(filteredPluginEnv(), "YAA_PLUGIN_STARTUP_NONCE="+nonce)

	if err := cmd.Start(); err != nil {
		cleanup()
		return nil, fmt.Errorf("%w: %v", ErrPluginProcessStart, err)
	}

	exited := make(chan struct{})
	client := &RPCClient{cmd: cmd, Exited: exited, cleanup: cleanup}
	// 唯一 cmd.Wait goroutine; 其他模块通过 WaitErr/ch 关闭读取.
	go func() {
		client.waitErr = cmd.Wait()
		close(exited)
	}()

	// Dial plugin endpoint
	dial := l.dial
	if dial == nil {
		dial = defaultDialPlugin
	}
	rpc, err := dial(ctx, endpoint)
	if err != nil {
		_ = client.Terminate()
		return nil, fmt.Errorf("%w: %v", ErrPluginConnectionTimeout, err)
	}
	client.rpc = rpc

	// 失败统一路径: Terminate + return.
	fail := func(err error) (*RPCClient, error) {
		_ = client.Terminate()
		return nil, err
	}

	// Handshake
	hello, err := rpc.Handshake(ctx, "1", d.Manifest.ID)
	if err != nil {
		return fail(fmt.Errorf("%w: %v", ErrPluginProtocolIncompatible, err))
	}
	// 校验 response: ProtocolVersion/PluginID/PluginVersion/StartupNonce 全部匹配.
	if hello.ProtocolVersion != "1" ||
		hello.PluginID != d.Manifest.ID ||
		hello.PluginVersion != d.Manifest.Version ||
		subtle.ConstantTimeCompare([]byte(hello.StartupNonce), []byte(nonce)) != 1 {
		return fail(ErrPluginProtocolIncompatible)
	}

	// Init
	if err := rpc.Init(ctx, cfg); err != nil {
		return fail(fmt.Errorf("%w: %v", ErrPluginInitFailed, err))
	}

	// Ready
	ready, err := rpc.Ready(ctx)
	if err != nil {
		return fail(fmt.Errorf("%w: %v", ErrPluginInitFailed, err))
	}
	if err := matchCapabilities(d.Manifest.Provides, ready.Capabilities); err != nil {
		return fail(err)
	}
	client.Capabilities = ready.Capabilities
	return client, nil
}

// validateConfigSchema 调用 validateSchemaValue 对插件 config 做完整 JSON Schema 子集校验.
func validateConfigSchema(schema map[string]any, cfg map[string]any) error {
	if schema == nil {
		return nil
	}
	return validateSchemaValue(schema, cfg, "config")
}

// validateSchemaValue 是 JSON Schema 子集递归校验器.
// 支持: type, required, properties, enum, minimum, maximum,
// exclusiveMinimum, exclusiveMaximum, minLength, maxLength, pattern,
// minItems, maxItems, items.
// 不支持的关键字(如 $ref, allOf, anyOf)静默跳过.
func validateSchemaValue(schema map[string]any, value any, path string) error {
	if schema == nil {
		return nil
	}

	// --- type ---
	if typeVal, ok := schema["type"]; ok {
		var types []string
		switch tv := typeVal.(type) {
		case string:
			types = []string{tv}
		case []any:
			for _, t := range tv {
				if s, ok := t.(string); ok {
					types = append(types, s)
				}
			}
		}
		if len(types) > 0 {
			if err := checkType(types, value, path); err != nil {
				return err
			}
		}
	}

	// --- enum ---
	if enumVal, ok := schema["enum"]; ok {
		if enumList, ok := enumVal.([]any); ok {
			if err := checkEnum(enumList, value, path); err != nil {
				return err
			}
		}
	}

	// --- numeric constraints ---
	if err := checkNumericConstraints(schema, value, path); err != nil {
		return err
	}

	// --- string constraints ---
	if err := checkStringConstraints(schema, value, path); err != nil {
		return err
	}

	// --- array constraints ---
	if err := checkArrayConstraints(schema, value, path); err != nil {
		return err
	}

	// --- object constraints: required + properties ---
	if err := checkObjectConstraints(schema, value, path); err != nil {
		return err
	}

	return nil
}

// checkType 校验 value 是否匹配 JSON Schema type 列表中的某一项.
func checkType(types []string, value any, path string) error {
	for _, t := range types {
		if matchesType(t, value) {
			return nil
		}
	}
	actual := jsonTypeName(value)
	return fmt.Errorf("%s: type mismatch: got %s, want %s", path, actual, strings.Join(types, "|"))
}

// matchesType 判断 value 是否符合单个 JSON Schema type 名称.
func matchesType(t string, value any) bool {
	switch t {
	case "null":
		return value == nil
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "integer":
		return isInteger(value)
	case "number":
		return isNumber(value)
	case "array":
		_, ok := value.([]any)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	}
	return false
}

// isNumber 判断 value 是数值类型 (float64 / int / int64 等).
func isNumber(v any) bool {
	switch v.(type) {
	case float64, float32, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return true
	}
	return false
}

// isInteger 判断 value 是整数: 数值类型且无小数部分.
func isInteger(v any) bool {
	if !isNumber(v) {
		return false
	}
	f := toFloat64(v)
	return f == math.Trunc(f)
}

// toFloat64 将数值类型 value 转为 float64. 调用前须确认 isNumber 为真.
func toFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int8:
		return float64(n)
	case int16:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case uint:
		return float64(n)
	case uint8:
		return float64(n)
	case uint16:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	}
	return 0
}

// jsonTypeName 返回 value 对应的 JSON Schema type 名称, 用于错误消息.
func jsonTypeName(value any) string {
	if value == nil {
		return "null"
	}
	switch value.(type) {
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	if isInteger(value) {
		return "integer"
	}
	if isNumber(value) {
		return "number"
	}
	return fmt.Sprintf("%T", value)
}

// checkEnum 校验 value 是否在枚举列表中.
func checkEnum(enumList []any, value any, path string) error {
	for _, e := range enumList {
		if jsonValuesEqual(e, value) {
			return nil
		}
	}
	return fmt.Errorf("%s: value %v not in enum %v", path, value, enumList)
}

// jsonValuesEqual 简单等值比较 (支持 JSON 原始类型).
func jsonValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	// 数值统一转 float64 比较, 兼容 int vs float64.
	if isNumber(a) && isNumber(b) {
		return toFloat64(a) == toFloat64(b)
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// checkNumericConstraints 校验 minimum/maximum/exclusiveMinimum/exclusiveMaximum.
func checkNumericConstraints(schema map[string]any, value any, path string) error {
	if !isNumber(value) {
		return nil
	}
	f := toFloat64(value)
	if minVal, ok := schema["minimum"]; ok && isNumber(minVal) {
		if f < toFloat64(minVal) {
			return fmt.Errorf("%s: value %v is less than minimum %v", path, value, minVal)
		}
	}
	if maxVal, ok := schema["maximum"]; ok && isNumber(maxVal) {
		if f > toFloat64(maxVal) {
			return fmt.Errorf("%s: value %v is greater than maximum %v", path, value, maxVal)
		}
	}
	if exMinVal, ok := schema["exclusiveMinimum"]; ok && isNumber(exMinVal) {
		if f <= toFloat64(exMinVal) {
			return fmt.Errorf("%s: value %v is not greater than exclusiveMinimum %v", path, value, exMinVal)
		}
	}
	if exMaxVal, ok := schema["exclusiveMaximum"]; ok && isNumber(exMaxVal) {
		if f >= toFloat64(exMaxVal) {
			return fmt.Errorf("%s: value %v is not less than exclusiveMaximum %v", path, value, exMaxVal)
		}
	}
	return nil
}

// checkStringConstraints 校验 minLength/maxLength/pattern.
func checkStringConstraints(schema map[string]any, value any, path string) error {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	runeLen := len([]rune(s))
	if minLenVal, ok := schema["minLength"]; ok {
		if minL, ok := toInt(minLenVal); ok && runeLen < minL {
			return fmt.Errorf("%s: string length %d is less than minLength %d", path, runeLen, minL)
		}
	}
	if maxLenVal, ok := schema["maxLength"]; ok {
		if maxL, ok := toInt(maxLenVal); ok && runeLen > maxL {
			return fmt.Errorf("%s: string length %d is greater than maxLength %d", path, runeLen, maxL)
		}
	}
	if patternVal, ok := schema["pattern"]; ok {
		if pattern, ok := patternVal.(string); ok {
			matched, err := regexp.MatchString(pattern, s)
			if err != nil {
				return fmt.Errorf("%s: invalid pattern %q: %w", path, pattern, err)
			}
			if !matched {
				return fmt.Errorf("%s: value %q does not match pattern %q", path, s, pattern)
			}
		}
	}
	return nil
}

// checkArrayConstraints 校验 minItems/maxItems/items.
func checkArrayConstraints(schema map[string]any, value any, path string) error {
	arr, ok := value.([]any)
	if !ok {
		return nil
	}
	if minItemsVal, ok := schema["minItems"]; ok {
		if minI, ok := toInt(minItemsVal); ok && len(arr) < minI {
			return fmt.Errorf("%s: array length %d is less than minItems %d", path, len(arr), minI)
		}
	}
	if maxItemsVal, ok := schema["maxItems"]; ok {
		if maxI, ok := toInt(maxItemsVal); ok && len(arr) > maxI {
			return fmt.Errorf("%s: array length %d is greater than maxItems %d", path, len(arr), maxI)
		}
	}
	if itemsVal, ok := schema["items"]; ok {
		if itemSchema, ok := itemsVal.(map[string]any); ok {
			for i, elem := range arr {
				elemPath := fmt.Sprintf("%s[%d]", path, i)
				if err := validateSchemaValue(itemSchema, elem, elemPath); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkObjectConstraints 校验 required 和 properties (递归).
func checkObjectConstraints(schema map[string]any, value any, path string) error {
	obj, ok := value.(map[string]any)
	if !ok {
		// required/properties 只对 object 有意义; 非 object 跳过.
		return nil
	}
	if obj == nil {
		obj = map[string]any{}
	}
	// required
	if requiredAny, ok := schema["required"]; ok {
		if reqList, ok := requiredAny.([]any); ok {
			for _, r := range reqList {
				name, ok := r.(string)
				if !ok {
					continue
				}
				if _, exists := obj[name]; !exists {
					return fmt.Errorf("%s: missing required field %q", path, name)
				}
			}
		}
	}
	// properties (只校验存在的字段)
	if propsAny, ok := schema["properties"]; ok {
		if props, ok := propsAny.(map[string]any); ok {
			for propName, propSchemaAny := range props {
				propVal, exists := obj[propName]
				if !exists {
					continue // 不存在的非 required 字段跳过
				}
				propSchema, ok := propSchemaAny.(map[string]any)
				if !ok {
					continue
				}
				propPath := path + "." + propName
				if err := validateSchemaValue(propSchema, propVal, propPath); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// toInt 将 JSON Schema 整数关键字值(float64 或 int 等)转为 int.
func toInt(v any) (int, bool) {
	if !isNumber(v) {
		return 0, false
	}
	return int(toFloat64(v)), true
}

func ensureMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

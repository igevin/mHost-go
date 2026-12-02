// Package dnsreload 把磁盘上的 DNS 规则读进来，并在规则文件变化时
// 触发重载。
//
// 规则有两个来源：UI 保存 Profile（保存后主动调 Load）与外部编辑规则
// 文件（靠监视文件变化）。两条路最后都汇到同一件事：算出规则集的版本
// 号，交给引擎换规则。版本变了，引擎把缓存整块作废。
package dnsreload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/storage"
)

// Source 是从某个目录读取 DNS 规则的来源。
//
// 目录要指向存放 DNS Profile 的那一层（数据目录里的 profiles/dns），
// 不递归：下面的 hosts Profile 与本包无关。
type Source struct {
	dir       string
	onProblem func(file string, err error)
}

// NewSource 创建规则来源。dir 是存放 DNS Profile 的目录。
func NewSource(dir string) *Source {
	return &Source{dir: dir}
}

// SetProblemHandler 设置非致命问题的回调。读目录时碰到无法判定归属的
// 文件（坏 JSON、与 DNS 无关的 Profile）会走这个回调，不阻断规则重载。
func (s *Source) SetProblemHandler(handler func(file string, err error)) {
	s.onProblem = handler
}

// Dir 返回规则目录。
func (s *Source) Dir() string {
	return s.dir
}

// Load 读取目录里的 DNS Profile，编译成规则集。
//
// 版本号由文件内容算出：内容变了版本就变了，引擎据此作废缓存。
//
// 容错分两级：
//
//   - mode 不是 dns 的文件：不是 DNS 规则，静默跳过；
//   - 目录里放的就是 DNS Profile，读不出、JSON 坏掉、内容坏了都意味着
//     那个 Profile 的规则会静默消失，所以返回错误（且不返回规则集），
//     调用方据此保留旧规则。
//
// 规则里单个域名非法只跳过那一条规则，其余规则照常生效；这类问题不算
// 致命，但也不会被吞掉：它们跟规则集一起返回给调用方。
func (s *Source) Load() (*dnsrule.RuleSet, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			// 目录还不存在：用户还没建过 DNS Profile。这是正常的空状态，
			// 不是坏文件 —— 报成错误会让每次启动都挂一条假 issue。
			return dnsrule.NewRuleSet(emptyVersion(), nil), nil
		}
		return nil, fmt.Errorf("read DNS profile directory %s: %w", s.dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	type sourceFile struct {
		name string
		data []byte
	}
	files := make([]sourceFile, 0, len(names))
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		files = append(files, sourceFile{name: name, data: data})
	}

	profiles := make([]storage.Profile, 0, len(files))
	digest := sha256.New()
	for _, file := range files {
		isDNS, err := looksLikeDNSProfile(file.data)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file.name, err)
		}
		if !isDNS {
			continue
		}
		var profile storage.Profile
		if err := json.Unmarshal(file.data, &profile); err != nil {
			return nil, fmt.Errorf("decode %s: %w", file.name, err)
		}
		profiles = append(profiles, profile)
		// 版本摘要只算参与编译的文件：与 DNS 无关的文件改了，不该换版本
		// 号，也就不该连带作废整块 DNS 缓存。
		digest.Write([]byte(file.name))
		digest.Write(file.data)
	}

	version := "fs-" + hex.EncodeToString(digest.Sum(nil))[:16]
	ruleSet, compileErr := dnsrule.Compile(version, profiles)
	if compileErr != nil {
		// 坏域名只跳过那一条规则，其余规则照常生效，不阻断整批重载。
		// 问题照样返回给调用方，不被吞掉。
		s.problem("", compileErr)
	}
	return ruleSet, compileErr
}

// looksLikeDNSProfile 判断一个文件是不是 DNS Profile：先当普通 JSON
// 读一遍看 mode 字段。读不出来就是坏文件，目录里放的都是 DNS Profile，
// 坏文件不能悄悄跳过。
func looksLikeDNSProfile(data []byte) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return false, fmt.Errorf("not a readable JSON object: %w", err)
	}
	raw, ok := fields["mode"]
	if !ok {
		return false, nil
	}
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		return false, fmt.Errorf("mode is not a string: %w", err)
	}
	return mode == string(storage.ModeDNS), nil
}

// emptyVersion 是空规则集的版本号。
func emptyVersion() string {
	return "fs-empty"
}

// problem 报一个非致命问题。
func (s *Source) problem(file string, err error) {
	if s.onProblem == nil {
		return
	}
	s.onProblem(file, err)
}

// Fingerprint 返回目录内容的指纹：文件名与内容的摘要。指纹变了说明
// 规则文件动过。
func (s *Source) Fingerprint() (string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			// 目录还不存在：当成空目录。监视器要继续活着，等目录出现。
			return emptyVersion(), nil
		}
		return "", fmt.Errorf("read DNS profile directory %s: %w", s.dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	digest := sha256.New()
	for _, name := range names {
		path := filepath.Join(s.dir, name)
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("stat %s: %w", path, err)
		}
		digest.Write([]byte(name))
		digest.Write([]byte(info.ModTime().UTC().Format(time.RFC3339Nano)))
		digest.Write([]byte(fmt.Sprintf("%d", info.Size())))
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// Watch 轮询规则目录，内容变了就调 onChange。ctx 取消即停止。
//
// 用轮询而不是 inotify：macOS 上没有稳定的 inotify 等价物，而规则
// 文件改动很稀疏，轮询的开销可以忽略。
func (s *Source) Watch(ctx context.Context, interval time.Duration, onChange func()) error {
	if interval <= 0 {
		interval = time.Second
	}
	fingerprint, err := s.Fingerprint()
	if err != nil {
		// 第一次读不到不算监视失败：目录可能还没建出来。继续轮询，等它
		// 出现 —— 监视器一死，外部改动规则文件就再也不会被发现了。
		fingerprint = ""
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			current, err := s.Fingerprint()
			if err != nil {
				continue
			}
			if current == fingerprint {
				continue
			}
			fingerprint = current
			onChange()
		}
	}
}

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
	"errors"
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
//   - 读不出、JSON 坏掉、mode 不是 dns 的文件：无法判定归属，跳过即可，
//     通过问题回调报一声，不阻断其它规则；
//   - 确定是 DNS Profile 但内容坏了（缺字段、错类型）：这是 DNS 规则
//     本身的问题，返回错误让调用方保留旧规则，别让规则静默失效。
func (s *Source) Load() (*dnsrule.RuleSet, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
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

	profiles := make([]storage.Profile, 0, len(names))
	var fatal []error
	digest := sha256.New()
	for _, name := range names {
		path := filepath.Join(s.dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			s.problem(name, fmt.Errorf("read: %w", err))
			continue
		}
		digest.Write([]byte(name))
		digest.Write(data)

		isDNS, err := looksLikeDNSProfile(data)
		if err != nil {
			s.problem(name, err)
			continue
		}
		if !isDNS {
			continue
		}
		var profile storage.Profile
		if err := json.Unmarshal(data, &profile); err != nil {
			fatal = append(fatal, fmt.Errorf("decode %s: %w", name, err))
			continue
		}
		profiles = append(profiles, profile)
	}

	version := "fs-" + hex.EncodeToString(digest.Sum(nil))[:16]
	ruleSet, compileErr := dnsrule.Compile(version, profiles)
	if compileErr != nil {
		// 坏域名只跳过那一条规则，其余规则照常生效，不阻断整批重载。
		s.problem("", compileErr)
	}
	return ruleSet, errors.Join(fatal...)
}

// looksLikeDNSProfile 判断一个文件是不是 DNS Profile：先当普通 JSON
// 读一遍看 mode 字段。读不出来就不是 DNS Profile（或者文件坏了），
// 交给调用方当非致命问题处理。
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
		return err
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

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
type Source struct {
	dir string
}

// NewSource 创建规则来源。dir 是存放 DNS Profile 的目录。
func NewSource(dir string) *Source {
	return &Source{dir: dir}
}

// Dir 返回规则目录。
func (s *Source) Dir() string {
	return s.dir
}

// Load 读取目录里的 DNS Profile，编译成规则集。
//
// 版本号由文件内容算出：内容变了版本就变了，引擎据此作废缓存。
// 目录里有个别文件损坏时不阻断其它规则，这些文件的问题合并进返回的
// error 里交给调用方记日志。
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
	var problems []error
	digest := sha256.New()
	for _, name := range names {
		path := filepath.Join(s.dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			problems = append(problems, fmt.Errorf("read %s: %w", name, err))
			continue
		}
		digest.Write([]byte(name))
		digest.Write(data)
		var profile storage.Profile
		if err := json.Unmarshal(data, &profile); err != nil {
			problems = append(problems, fmt.Errorf("decode %s: %w", name, err))
			continue
		}
		if profile.Mode != storage.ModeDNS {
			continue
		}
		profiles = append(profiles, profile)
	}

	version := "fs-" + hex.EncodeToString(digest.Sum(nil))[:16]
	ruleSet, err := dnsrule.Compile(version, profiles)
	if err != nil {
		problems = append(problems, err)
	}
	return ruleSet, errors.Join(problems...)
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

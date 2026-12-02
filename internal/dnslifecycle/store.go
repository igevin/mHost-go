package dnslifecycle

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type RecoveryKind string

const (
	KindManual    RecoveryKind = "manual"
	KindDHCPEmpty RecoveryKind = "dhcp_empty"
)

type DNSState struct {
	Service string       `json:"service"`
	Kind    RecoveryKind `json:"kind"`
	Servers []string     `json:"servers,omitempty"`
}

// Owner 标识“谁留下的这份恢复记录”。
//
// 用来做互斥检测：记录还在、owner 进程还活着，说明另一个实例正在接管
// 系统 DNS，这时不能抢，也不能把它的状态恢复掉。
type Owner struct {
	PID      int    `json:"pid,omitempty"`
	Instance string `json:"instance,omitempty"`
	// Path 是留下这份记录的应用的可执行路径。
	//
	// PID 会被复用：光看 PID 存活会把别的程序当成“主人还活着”，提权
	// proxy 会一直等着不恢复系统 DNS。有了路径就能确认这个 PID 确实
	// 还是那个应用。
	Path string `json:"path,omitempty"`
}

// RecoveryRecord 是一次 DNS 接管会话的恢复记录：原始 DNS 加上留下这份
// 记录的实例。Owner 是记账信息，不属于 DNS 配置本身。
type RecoveryRecord struct {
	Original DNSState `json:"original"`
	Owner    Owner    `json:"owner,omitempty"`
}

type Store interface {
	Save(RecoveryRecord) error
	Load() (RecoveryRecord, error)
	Pending() (bool, error)
	Clear() error
	// SaveBaseline 记下“上次看到的系统 DNS”，用来发现用户手动改过 DNS。
	SaveBaseline(DNSState) error
	// LoadBaseline 读回上次看到的系统 DNS。没有记录时 ok 为 false。
	LoadBaseline() (DNSState, bool, error)
}

// RecoveryMarkerFileName 是恢复标记的文件名。
//
// 提权 proxy 恢复完系统 DNS 后要清掉标记：它没有存储对象，只能按名字找。
const RecoveryMarkerFileName = "recovery_pending"

// RecoveryPathProvider 可选：存储能给出恢复记录的文件路径。
//
// 提权 proxy 要读这份记录：主人没了的时候它得知道系统 DNS 该恢复成什么
// 样子。
type RecoveryPathProvider interface {
	RecoveryPath() string
	// RecoveryMarkerPath 返回恢复标记的文件路径。
	RecoveryMarkerPath() string
}

type FileStore struct {
	directory string
}

// RecoveryPath 返回恢复记录的文件路径。
func (s *FileStore) RecoveryPath() string {
	return s.originalPath()
}

// RecoveryMarkerPath 返回恢复标记的文件路径。
func (s *FileStore) RecoveryMarkerPath() string {
	return s.markerPath()
}

func NewFileStore(directory string) *FileStore {
	return &FileStore{directory: directory}
}

func (s *FileStore) Save(record RecoveryRecord) error {
	if err := os.MkdirAll(s.directory, 0o700); err != nil {
		return fmt.Errorf("create recovery directory: %w", err)
	}
	if err := os.Chmod(s.directory, 0o700); err != nil {
		return fmt.Errorf("secure recovery directory: %w", err)
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode original DNS: %w", err)
	}
	data = append(data, '\n')
	if err := writePrivateFile(s.originalPath(), data); err != nil {
		return fmt.Errorf("save original DNS: %w", err)
	}
	if err := writePrivateFile(s.markerPath(), []byte("DNS recovery required\n")); err != nil {
		return fmt.Errorf("save recovery marker: %w", err)
	}
	return nil
}

func (s *FileStore) Load() (RecoveryRecord, error) {
	pending, err := s.Pending()
	if err != nil {
		return RecoveryRecord{}, err
	}
	if !pending {
		return RecoveryRecord{}, fmt.Errorf("no DNS recovery is pending")
	}
	data, err := os.ReadFile(s.originalPath())
	if err != nil {
		return RecoveryRecord{}, fmt.Errorf("read original DNS: %w", err)
	}
	var record RecoveryRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return RecoveryRecord{}, fmt.Errorf("decode original DNS: %w", err)
	}
	if record.Original.Service == "" {
		// 旧版本写的是裸的 DNSState。读不出来就按旧结构再解析一次：
		// 解析不了的话，恢复记录卡在那儿，系统 DNS 会一直指着 127.0.0.1，
		// 用户只能手动删文件。
		var legacy DNSState
		if err := json.Unmarshal(data, &legacy); err != nil {
			return RecoveryRecord{}, fmt.Errorf("decode original DNS: %w", err)
		}
		if legacy.Service == "" {
			return RecoveryRecord{}, fmt.Errorf("invalid original DNS state")
		}
		record.Original = legacy
	}
	if record.Original.Kind != KindManual && record.Original.Kind != KindDHCPEmpty {
		return RecoveryRecord{}, fmt.Errorf("invalid original DNS state")
	}
	return record, nil
}

func (s *FileStore) Pending() (bool, error) {
	_, err := os.Stat(s.markerPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat recovery marker: %w", err)
	}
	return true, nil
}

func (s *FileStore) Clear() error {
	if err := removeIfExists(s.markerPath()); err != nil {
		return fmt.Errorf("remove recovery marker: %w", err)
	}
	if err := removeIfExists(s.originalPath()); err != nil {
		return fmt.Errorf("remove original DNS: %w", err)
	}
	return nil
}

// SaveBaseline 记下上次看到的系统 DNS。它不是恢复状态：恢复完成后也要
// 留着，下次启动才知道用户有没有手动改过 DNS。
func (s *FileStore) SaveBaseline(state DNSState) error {
	if err := os.MkdirAll(s.directory, 0o700); err != nil {
		return fmt.Errorf("create recovery directory: %w", err)
	}
	if err := os.Chmod(s.directory, 0o700); err != nil {
		return fmt.Errorf("secure recovery directory: %w", err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode last known DNS: %w", err)
	}
	data = append(data, '\n')
	if err := writePrivateFile(s.baselinePath(), data); err != nil {
		return fmt.Errorf("save last known DNS: %w", err)
	}
	return nil
}

// LoadBaseline 读回上次看到的系统 DNS。
func (s *FileStore) LoadBaseline() (DNSState, bool, error) {
	data, err := os.ReadFile(s.baselinePath())
	if errors.Is(err, fs.ErrNotExist) {
		return DNSState{}, false, nil
	}
	if err != nil {
		return DNSState{}, false, fmt.Errorf("read last known DNS: %w", err)
	}
	var state DNSState
	if err := json.Unmarshal(data, &state); err != nil {
		return DNSState{}, false, fmt.Errorf("decode last known DNS: %w", err)
	}
	if state.Service == "" || (state.Kind != KindManual && state.Kind != KindDHCPEmpty) {
		return DNSState{}, false, fmt.Errorf("invalid last known DNS state")
	}
	return state, true, nil
}

func (s *FileStore) baselinePath() string {
	return filepath.Join(s.directory, "last-known-dns.json")
}

func (s *FileStore) originalPath() string {
	return filepath.Join(s.directory, "original-dns.json")
}

func (s *FileStore) markerPath() string {
	return filepath.Join(s.directory, RecoveryMarkerFileName)
}

func writePrivateFile(path string, data []byte) (returnErr error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".phase0-recovery-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() {
		_ = file.Close()
		_ = os.Remove(temporary)
	}()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	return nil
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

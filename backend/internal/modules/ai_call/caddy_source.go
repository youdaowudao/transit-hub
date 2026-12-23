package ai_call

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type caddyGrant struct {
	WorkspaceID string   `json:"workspaceId"`
	Hosts       []string `json:"hosts"`
	Runtime     bool     `json:"runtime"`
}

type caddySourceConfig struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	AccessFile   string       `json:"accessFile"`
	RotationGlob string       `json:"rotationGlob"`
	Grants       []caddyGrant `json:"grants"`
}

type caddySourceInfo struct {
	ID                    string   `json:"id"`
	Name                  string   `json:"name"`
	Hosts                 []string `json:"hosts"`
	Runtime               bool     `json:"runtime"`
	Available             bool     `json:"available"`
	AccessAvailable       bool     `json:"accessAvailable"`
	RuntimeEntryAvailable bool     `json:"runtimeEntryAvailable"`
	Reason                string   `json:"reason,omitempty"`
}

type caddySource struct {
	caddySourceConfig
	slot chan struct{}
}

type caddyService struct {
	sources     []caddySource
	reason      string
	runtimeSlot chan struct{}
	localSlot   chan struct{}
	ranges      *caddyRangeCache
	// Tests can provide a private synthetic journal stream. Production uses the fixed unit below.
	journalReader func(context.Context, time.Time, time.Time) (io.ReadCloser, func() error, error)
}

const caddyNoSource = "当前 Hub 没有配置此 Caddy 日志源，请由运维确认日志所在服务器及可用的只读入口。"
const defaultCaddyAccessFile = "/var/log/caddy/api-access.log"
const caddySnapshotChanged = "日志已轮转或历史页无法继续，请按原时间重新查询第一页"
const caddyScanInterrupted = "日志扫描时间已到或被取消，已读取的计数为下限；请缩小时间范围重新查询"

func (s *Service) SetCaddySources(config string) {
	reader := &caddyService{runtimeSlot: make(chan struct{}, 1), localSlot: make(chan struct{}, 1), ranges: &caddyRangeCache{}, journalReader: openCaddyJournal}
	s.caddy = reader
	if strings.TrimSpace(config) == "" {
		reader.reason = caddyNoSource
		return
	}
	var sources []caddySourceConfig
	decoder := json.NewDecoder(strings.NewReader(config))
	decoder.DisallowUnknownFields()
	var tail any
	if decoder.Decode(&sources) != nil || decoder.Decode(&tail) != io.EOF {
		reader.reason = "Caddy 日志源配置格式错误，请由运维核对 TRANSITHUB_CADDY_SOURCES_JSON"
		return
	}
	ids := map[string]bool{}
	paths := map[string]bool{}
	runtimeWorkspaces := map[string]bool{}
	for _, source := range sources {
		if source.RotationGlob != "" && filepath.Base(source.RotationGlob) == source.RotationGlob {
			source.RotationGlob = filepath.Join(filepath.Dir(source.AccessFile), source.RotationGlob)
		}
		if !validCaddySource(source) || ids[source.ID] || paths[source.AccessFile] {
			reader.reason = "Caddy 日志源配置中的编号、固定文件、轮转模式或工作区授权无效，请由运维核对配置"
			reader.sources = nil
			return
		}
		ids[source.ID] = true
		paths[source.AccessFile] = true
		for _, grant := range source.Grants {
			if !grant.Runtime {
				continue
			}
			if runtimeWorkspaces[grant.WorkspaceID] {
				reader.reason = "同一工作区的 caddy.service 运行日志只能配置一次，请由运维合并重复来源"
				reader.sources = nil
				return
			}
			runtimeWorkspaces[grant.WorkspaceID] = true
		}
		slot := make(chan struct{}, 1)
		if filepath.Dir(source.AccessFile) == filepath.Dir(defaultCaddyAccessFile) {
			slot = reader.localSlot
		}
		reader.sources = append(reader.sources, caddySource{source, slot})
	}
}

func validCaddySource(source caddySourceConfig) bool {
	if !requestIDPattern.MatchString(source.ID) || !validReadText(source.Name, 128) || !filepath.IsAbs(source.AccessFile) ||
		filepath.Clean(source.AccessFile) != source.AccessFile || strings.ContainsAny(source.AccessFile, "*?[") {
		return false
	}
	if source.RotationGlob != "" {
		// A fixed glob anchored to the same filename family; never glob a directory.
		if filepath.Dir(source.RotationGlob) != filepath.Dir(source.AccessFile) || strings.ContainsAny(filepath.Dir(source.RotationGlob), "*?[") ||
			!strings.HasPrefix(filepath.Base(source.RotationGlob), filepath.Base(source.AccessFile)) {
			// Caddy default rotation places the suffix before the extension.
			base := strings.TrimSuffix(filepath.Base(source.AccessFile), filepath.Ext(source.AccessFile))
			if filepath.Dir(source.RotationGlob) != filepath.Dir(source.AccessFile) || strings.ContainsAny(filepath.Dir(source.RotationGlob), "*?[") ||
				!strings.HasPrefix(filepath.Base(source.RotationGlob), base+"-") {
				return false
			}
		}
		if _, err := filepath.Match(source.RotationGlob, source.AccessFile); err != nil {
			return false
		}
	}
	grants := map[string]bool{}
	for _, grant := range source.Grants {
		if !requestIDPattern.MatchString(grant.WorkspaceID) || grants[grant.WorkspaceID] || len(grant.Hosts) == 0 {
			return false
		}
		grants[grant.WorkspaceID] = true
		hosts := map[string]bool{}
		for _, host := range grant.Hosts {
			if !validCaddyHost(host) || hosts[strings.ToLower(host)] {
				return false
			}
			hosts[strings.ToLower(host)] = true
		}
	}
	return len(grants) != 0
}

func validCaddyHost(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, ch := range host {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '.') {
			return false
		}
	}
	return true
}

func (source caddySource) grant(workspace string) (caddyGrant, bool) {
	for _, grant := range source.Grants {
		if grant.WorkspaceID == workspace {
			return grant, true
		}
	}
	return caddyGrant{}, false
}

func (grant caddyGrant) allows(host string) bool {
	for _, allowed := range grant.Hosts {
		if strings.EqualFold(allowed, host) {
			return true
		}
	}
	return false
}

func (source caddySource) info(grant caddyGrant) caddySourceInfo {
	info := caddySourceInfo{ID: source.ID, Name: source.Name, Hosts: grant.Hosts, Runtime: grant.Runtime}
	file, _, err := openCaddyFile(source.AccessFile)
	if err == nil {
		file.Close()
		info.AccessAvailable = true
	} else if source.RotationGlob != "" {
		// A rotation can briefly leave no active file while old files are
		// still available. Preserve the authorized historical query path.
		matches, _ := filepath.Glob(source.RotationGlob)
		for _, path := range matches {
			file, _, err = openCaddyFile(path)
			if err == nil {
				file.Close()
				info.AccessAvailable = true
				break
			}
		}
	}
	if grant.Runtime {
		// Finding journalctl establishes an entry point. Only the actual
		// runtime query can establish access to its journal records.
		_, err := exec.LookPath("journalctl")
		info.RuntimeEntryAvailable = err == nil
	}
	info.Available = info.AccessAvailable || info.RuntimeEntryAvailable
	if !info.AccessAvailable {
		info.Reason = "无法打开已配置的 Caddy 访问日志，请检查日志文件及服务读取权限"
	}
	if grant.Runtime && !info.RuntimeEntryAvailable {
		if info.Reason != "" {
			info.Reason += "；"
		}
		info.Reason += "当前 Hub 没有可用的 journalctl 运行日志入口"
	}
	return info
}

// Local settings can select an access log in the standard Caddy directory.
// The AI query itself cannot choose a filesystem path or change host grants.
type localCaddyConfig struct {
	AccessFile string   `json:"accessFile"`
	Hosts      []string `json:"hosts"`
	Runtime    bool     `json:"runtime"`
}

func defaultLocalCaddyConfig(origin string) localCaddyConfig {
	config := localCaddyConfig{AccessFile: defaultCaddyAccessFile, Hosts: []string{}}
	if parsed, err := url.Parse(origin); err == nil {
		host := strings.ToLower(parsed.Hostname())
		if validCaddyHost(host) && net.ParseIP(host) == nil && host != "localhost" {
			config.Hosts = []string{host}
		}
	}
	return config
}

func (config localCaddyConfig) source(workspace string) (caddySourceConfig, bool) {
	path := config.AccessFile
	if filepath.Dir(path) != filepath.Dir(defaultCaddyAccessFile) || filepath.Ext(path) != ".log" {
		return caddySourceConfig{}, false
	}
	source := caddySourceConfig{ID: "local-caddy", Name: "本机 Caddy", AccessFile: path,
		RotationGlob: strings.TrimSuffix(path, ".log") + "-*.log*",
		Grants:       []caddyGrant{{WorkspaceID: workspace, Hosts: config.Hosts, Runtime: config.Runtime}}}
	return source, validCaddySource(source)
}

func (s *Service) localCaddySettings(workspace, raw, origin string, localAllowed bool) (localCaddyConfig, bool) {
	config := defaultLocalCaddyConfig(origin)
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &config); err != nil {
			config = localCaddyConfig{AccessFile: defaultCaddyAccessFile, Hosts: []string{}}
		}
	}
	if s.caddy == nil || !localAllowed {
		return config, false
	}
	for _, source := range s.caddy.sources {
		if _, ok := source.grant(workspace); ok {
			return config, false
		}
	}
	return config, true
}

func (s *Service) caddyReader(workspace, raw, origin string, localAllowed bool) *caddyService {
	config, editable := s.localCaddySettings(workspace, raw, origin, localAllowed)
	if !editable {
		return s.caddy
	}
	if raw == "" && s.caddy.reason != "" && s.caddy.reason != caddyNoSource {
		return s.caddy
	}
	source, valid := config.source(workspace)
	reader := *s.caddy
	reader.sources = nil
	if !valid {
		reader.reason = "请在本页填写 Caddy 日志文件和主站对外域名，再保存日志配置。"
		return &reader
	}
	reader.sources = []caddySource{{source, reader.localSlot}}
	reader.reason = ""
	return &reader
}

func (s *Service) caddySources(workspace, raw, origin string, localAllowed bool) []caddySourceInfo {
	reader := s.caddyReader(workspace, raw, origin, localAllowed)
	if reader == nil {
		return nil
	}
	var infos []caddySourceInfo
	for _, source := range reader.sources {
		if grant, ok := source.grant(workspace); ok {
			infos = append(infos, source.info(grant))
		}
	}
	return infos
}

func (s *Service) caddyUnavailableReason(workspace, raw, origin string, localAllowed bool) string {
	reader := s.caddyReader(workspace, raw, origin, localAllowed)
	if reader != nil && reader.reason != "" {
		return reader.reason
	}
	return caddyNoSource
}

func openCaddyFile(path string) (*os.File, os.FileInfo, error) {
	// Refuse special files and symbolic links; opening a FIFO cannot block.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, nil, errors.New("日志不是可读取的普通文件")
	}
	return file, info, nil
}

type caddyFileBoundary struct {
	ID   string `json:"id"`
	Size int64  `json:"size"`
}

type caddyFile struct {
	file       *os.File
	boundary   caddyFileBoundary
	compressed bool
	current    bool
	modified   time.Time
	version    caddyFileVersion
	capturedAt time.Time
}

func caddyHash(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type caddySnapshotPlan struct {
	current   os.FileInfo
	rotations []string
}

func captureCaddySnapshotPlan(source caddySource) (caddySnapshotPlan, error) {
	plan := caddySnapshotPlan{}
	plan.current, _ = os.Lstat(source.AccessFile)
	if source.RotationGlob != "" {
		matches, err := filepath.Glob(source.RotationGlob)
		if err != nil {
			return plan, err
		}
		plan.rotations = matches
	}
	return plan, nil
}

func openSnapshot(source caddySource, prior []caddyFileBoundary, coverage *caddyCoverage) ([]caddyFile, error) {
	plan, err := captureCaddySnapshotPlan(source)
	if err != nil {
		return nil, err
	}
	return openCaddySnapshot(source, plan, prior, coverage)
}

func openCaddySnapshot(source caddySource, plan caddySnapshotPlan, prior []caddyFileBoundary, coverage *caddyCoverage) ([]caddyFile, error) {
	paths := append([]string{source.AccessFile}, plan.rotations...)
	sort.Strings(paths)
	files := make([]caddyFile, 0, len(paths))
	seen := map[string]bool{}
	seenInode := map[[2]uint64]bool{}
	success := false
	defer func() {
		if !success {
			closeCaddyFiles(files)
		}
	}()
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		file, info, err := openCaddyFile(path)
		if err != nil {
			if prior != nil {
				return nil, errors.New(caddySnapshotChanged)
			}
			coverage.incomplete("部分固定访问日志或轮转文件无法打开，请由运维检查文件及读取权限")
			continue
		}
		stat := info.Sys().(*syscall.Stat_t)
		inode := [2]uint64{uint64(stat.Dev), uint64(stat.Ino)}
		if seenInode[inode] {
			file.Close()
			if prior != nil {
				return nil, errors.New(caddySnapshotChanged)
			}
			coverage.incomplete("固定日志在开启期间发生轮转，重复文件未计入；请重新查询")
			continue
		}
		seenInode[inode] = true
		boundary := caddyFileBoundary{ID: caddyHash([]any{source.ID, path, stat.Dev, stat.Ino}), Size: info.Size()}
		files = append(files, caddyFile{file: file, boundary: boundary, compressed: strings.HasSuffix(path, ".gz"), current: path == source.AccessFile, modified: info.ModTime(), version: caddyVersion(info), capturedAt: time.Now()})
	}
	if len(files) == 0 {
		return nil, errors.New("没有可读的固定访问日志文件")
	}
	// Opening multiple fixed files is not atomic with Caddy's rotation.
	// Recheck the captured directory roster and identities before declaring
	// the scan complete, without reading or hashing any log content.
	after, err := captureCaddySnapshotPlan(source)
	changed := err != nil || !slices.Equal(plan.rotations, after.rotations) ||
		(plan.current == nil) != (after.current == nil) ||
		plan.current != nil && after.current != nil && !os.SameFile(plan.current, after.current)
	for _, file := range files {
		currentInfo, pathErr := os.Lstat(file.file.Name())
		openedInfo, fileErr := file.file.Stat()
		if pathErr != nil || fileErr != nil || !os.SameFile(currentInfo, openedInfo) ||
			openedInfo.Size() < file.boundary.Size || !file.current && openedInfo.Size() != file.boundary.Size {
			changed = true
			break
		}
	}
	if changed {
		if prior != nil {
			return nil, errors.New(caddySnapshotChanged)
		}
		coverage.incomplete("日志在建立读取范围时发生轮转或文件变化，本次只统计可确认的已读取记录；请重新查询")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].boundary.ID < files[j].boundary.ID })
	if prior != nil {
		if len(prior) != len(files) {
			return nil, errors.New(caddySnapshotChanged)
		}
		for i := range files {
			if files[i].boundary.ID != prior[i].ID || prior[i].Size < 0 || files[i].boundary.Size < prior[i].Size ||
				files[i].compressed && files[i].boundary.Size != prior[i].Size {
				return nil, errors.New(caddySnapshotChanged)
			}
			files[i].boundary.Size = prior[i].Size
		}
	}
	// Scan the current file first and then recent rotations to maximize
	// useful incident-window coverage within the fixed request deadline.
	// Cursor boundaries remain independently sorted by file identity.
	sort.Slice(files, func(i, j int) bool {
		if files[i].current != files[j].current {
			return files[i].current
		}
		if !files[i].modified.Equal(files[j].modified) {
			return files[i].modified.After(files[j].modified)
		}
		return files[i].boundary.ID < files[j].boundary.ID
	})
	success = true
	return files, nil
}

func closeCaddyFiles(files []caddyFile) {
	for _, file := range files {
		file.file.Close()
	}
}

type caddyCoverage struct {
	SourceID           string     `json:"sourceId"`
	Bytes              int64      `json:"scannedBytes"`
	PhysicalBytes      int64      `json:"physicalScannedBytes"`
	PhysicalLines      int64      `json:"physicalScannedLines"`
	SharedScan         bool       `json:"sharedScan,omitempty"`
	ElapsedMS          float64    `json:"elapsedMs"`
	Lines              int64      `json:"scannedLines"`
	Matched            int64      `json:"matchedLines"`
	Start              *time.Time `json:"actualStart,omitempty"`
	End                *time.Time `json:"actualEnd,omitempty"`
	Complete           bool       `json:"complete"`
	Reasons            []string   `json:"reasons,omitempty"`
	RotationConfigured bool       `json:"rotationConfigured"`
	reusedNonempty     bool
}

func (coverage *caddyCoverage) observe(t time.Time) {
	if coverage.Start == nil || t.Before(*coverage.Start) {
		coverage.Start = &t
	}
	if coverage.End == nil || t.After(*coverage.End) {
		coverage.End = &t
	}
}

func (coverage *caddyCoverage) incomplete(reason string) {
	coverage.Complete = false
	coverage.note(reason)
}
func (coverage *caddyCoverage) note(reason string) {
	for _, previous := range coverage.Reasons {
		if previous == reason {
			return
		}
	}
	coverage.Reasons = append(coverage.Reasons, reason)
}

type caddyCountReader struct {
	reader io.Reader
	bytes  int64
}

func (r *caddyCountReader) Read(buf []byte) (int, error) {
	n, err := r.reader.Read(buf)
	r.bytes += int64(n)
	return n, err
}

type caddyContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r caddyContextReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buf)
}

// ReadBytes keeps the final incomplete line distinct from a newline-terminated
// JSON record and avoids silently dropping an overlong record.
func scanCaddyLines(ctx context.Context, reader io.Reader, coverage *caddyCoverage, visit func([]byte, int64)) {
	buffer := bufio.NewReaderSize(caddyContextReader{ctx, reader}, 64<<10)
	var offset int64
	for {
		if ctx.Err() != nil {
			coverage.incomplete(caddyScanInterrupted)
			return
		}
		line, err := buffer.ReadSlice('\n')
		position := offset
		offset += int64(len(line))
		// A record larger than the entire response budget cannot be returned as-is.
		if err == bufio.ErrBufferFull {
			assembled := append([]byte(nil), line...)
			tooLarge := false
			for err == bufio.ErrBufferFull {
				line, err = buffer.ReadSlice('\n')
				offset += int64(len(line))
				if len(assembled)+len(line) > 8<<20 {
					tooLarge = true
				}
				if !tooLarge {
					assembled = append(assembled, line...)
				}
			}
			if tooLarge {
				coverage.Lines++
				coverage.incomplete("存在超过单次结果容量的日志行，请由运维核查日志记录大小")
				if err != nil {
					return
				}
				continue
			}
			line = assembled
		}
		if err != nil {
			if len(line) > 0 {
				coverage.incomplete("日志末尾记录未写完，未计入该行；可稍后重新查询")
			}
			if err != io.EOF {
				if ctx.Err() != nil {
					coverage.incomplete(caddyScanInterrupted)
				} else {
					coverage.incomplete("日志读取中断或压缩文件损坏，请由运维检查固定日志源后重试")
				}
			}
			return
		}
		coverage.Lines++
		visit(line, position)
	}
}

func caddyDecode(line []byte) (map[string]any, bool) {
	var obj map[string]any
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var tail any
	if decoder.Decode(&obj) != nil || obj == nil || decoder.Decode(&tail) != io.EOF {
		return nil, false
	}
	return obj, true
}

// A rotation name describes when Caddy rotated the file. It cannot prove
// that every record precedes that instant when clocks or write order change.
// Remember only ranges verified by a complete scan of an unchanged archive.
type caddyFileVersion struct {
	Size              int64
	Modified, Changed syscall.Timespec
}

func caddyVersion(info os.FileInfo) caddyFileVersion {
	stat := info.Sys().(*syscall.Stat_t)
	return caddyFileVersion{info.Size(), stat.Mtim, stat.Ctim}
}

func (file caddyFile) unchangedArchive() bool {
	// Avoid remembering a freshly written archive. A rewrite within the
	// filesystem's timestamp tick can otherwise retain the same size and
	// ctime even if its mtime is restored. Established archives are immutable
	// during normal Caddy rotation; a new or still-changing archive is read.
	changed := time.Unix(file.version.Changed.Sec, file.version.Changed.Nsec)
	if file.current || file.version.Size != file.boundary.Size || file.capturedAt.Sub(changed) < 2*time.Second {
		return false
	}
	info, err := file.file.Stat()
	return err == nil && caddyVersion(info) == file.version
}

type caddyRangeKey struct {
	fileID, grant string
}

type caddyFileRange struct {
	version    caddyFileVersion
	start, end *time.Time
	nonempty   bool
}

type caddyRangeCache struct {
	mu    sync.Mutex
	files map[caddyRangeKey]caddyFileRange
}

func (cache *caddyRangeCache) lookup(key caddyRangeKey, file caddyFile, start, end time.Time) (caddyFileRange, bool) {
	cache.mu.Lock()
	bounds, exists := cache.files[key]
	cache.mu.Unlock()
	if !exists || bounds.version != file.version || !file.unchangedArchive() {
		return caddyFileRange{}, false
	}
	return bounds, bounds.start == nil || bounds.end.Before(start) || !bounds.start.Before(end)
}

func (cache *caddyRangeCache) remember(key caddyRangeKey, file caddyFile, coverage caddyCoverage) {
	if !coverage.Complete || !file.unchangedArchive() {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	// The rolling files and host grants may change over the process lifetime.
	// Keep this metadata small; eviction simply causes a fresh scan.
	if len(cache.files) >= 256 || cache.files == nil {
		cache.files = make(map[caddyRangeKey]caddyFileRange)
	}
	cache.files[key] = caddyFileRange{file.version, coverage.Start, coverage.End, coverage.Lines > 0}
}

// Only the authorization host and timestamp are needed before the time filter.
// Caddy's normal JSON has literal, unique field names. Unusual encodings use
// the original decoder, which matches keys case-sensitively and replaces
// duplicate objects instead of merging them into a struct.
func caddyAccessScope(line []byte) (string, time.Time, bool, bool, map[string]any) {
	var fields struct {
		TS      float64 `json:"ts"`
		Request struct {
			Host string `json:"host"`
		} `json:"request"`
	}
	if caddyPlainAccessKeys(line) && json.Unmarshal(line, &fields) == nil {
		stamp, ok := caddyTime(fields.TS)
		return caddyHost(fields.Request.Host), stamp, ok, true, nil
	}
	raw, valid := caddyDecode(line)
	if !valid {
		return "", time.Time{}, false, false, nil
	}
	stamp, ok := caddyTime(raw["ts"])
	return caddyHost(mainGet(raw["request"], "host")), stamp, ok, true, raw
}

func caddyPlainAccessKeys(line []byte) bool {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' || bytes.IndexByte(line, '\\') >= 0 {
		return false
	}
	// The struct decoder is case-insensitive and merges repeated fields. Use
	// it only if these three names cannot have alternate spellings or repeats.
	// Checking all quoted strings (including values) is conservative.
	var ts, request, host bool
	for {
		start := bytes.IndexByte(line, '"')
		if start < 0 {
			return true
		}
		line = line[start+1:]
		end := bytes.IndexByte(line, '"')
		if end < 0 {
			return false
		}
		value := line[:end]
		line = line[end+1:]
		switch {
		case bytes.EqualFold(value, []byte("ts")):
			if ts || !bytes.Equal(value, []byte("ts")) {
				return false
			}
			ts = true
		case bytes.EqualFold(value, []byte("request")):
			if request || !bytes.Equal(value, []byte("request")) {
				return false
			}
			request = true
		case bytes.EqualFold(value, []byte("host")):
			if host || !bytes.Equal(value, []byte("host")) {
				return false
			}
			host = true
		}
	}
}

type caddyAccessScan struct {
	start, end time.Time
	coverage   *caddyCoverage
	visit      func(caddyRecord)
}

func scanAccess(ctx context.Context, source caddySource, grant caddyGrant, files []caddyFile, start, end time.Time, coverage *caddyCoverage, cache *caddyRangeCache, visit func(caddyRecord)) {
	scanAccessWindows(ctx, source, grant, files, cache, []caddyAccessScan{{start: start, end: end, coverage: coverage, visit: visit}})
}

// Read each fixed snapshot file once for independent query windows of the
// same granted source. Only records within one of those exact windows are
// decoded/projected. Each consumer retains its own matches and coverage.
func scanAccessWindows(ctx context.Context, source caddySource, grant caddyGrant, files []caddyFile, cache *caddyRangeCache, windows []caddyAccessScan) {
	grantID := caddyHash(grant)
	for _, file := range files {
		if ctx.Err() != nil {
			for _, window := range windows {
				window.coverage.incomplete(caddyScanInterrupted)
			}
			break
		}
		key := caddyRangeKey{file.boundary.ID, grantID}
		active := make([]caddyAccessScan, 0, len(windows))
		for _, window := range windows {
			bounds, skip := cache.lookup(key, file, window.start, window.end)
			if !skip {
				active = append(active, window)
				continue
			}
			coverage := window.coverage
			coverage.reusedNonempty = coverage.reusedNonempty || bounds.nonempty
			if bounds.start != nil {
				coverage.observe(*bounds.start)
				coverage.observe(*bounds.end)
			}
		}
		if len(active) == 0 {
			continue
		}
		fileCoverage := caddyCoverage{Complete: true}
		count := &caddyCountReader{reader: io.LimitReader(file.file, file.boundary.Size)}
		var reader io.Reader = count
		var gzipFile *gzip.Reader
		if file.compressed {
			var err error
			gzipFile, err = gzip.NewReader(caddyContextReader{ctx, count})
			if err != nil {
				for i, window := range active {
					window.coverage.Bytes += count.bytes
					if len(active) > 1 {
						window.coverage.SharedScan = true
					}
					if i == 0 {
						window.coverage.PhysicalBytes += count.bytes
					}
					window.coverage.incomplete("轮转压缩日志无法解压，请由运维检查日志文件后重试")
				}
				continue
			}
			reader = gzipFile
		}
		matched := make([]caddyAccessScan, 0, len(active))
		scanCaddyLines(ctx, reader, &fileCoverage, func(line []byte, position int64) {
			host, stamp, validTime, validJSON, raw := caddyAccessScope(line)
			if !validJSON {
				fileCoverage.incomplete("日志中存在无法解析的记录，请由运维核查日志编码或损坏记录")
				return
			}
			if !grant.allows(host) {
				return
			}
			if !validTime {
				fileCoverage.incomplete("已授权域名的部分访问记录缺少有效时间，未计入；请由运维核对日志编码")
				return
			}
			fileCoverage.observe(stamp)
			// The route always has at least one active interval. Compare exact
			// timestamps and avoid projecting records from the gaps.
			matched = matched[:0]
			for _, window := range active {
				if !stamp.Before(window.start) && stamp.Before(window.end) {
					matched = append(matched, window)
				}
			}
			if len(matched) == 0 {
				return
			}
			if raw == nil {
				var ok bool
				raw, ok = caddyDecode(line)
				if !ok {
					fileCoverage.incomplete("日志中存在无法解析的记录，请由运维核查日志编码或损坏记录")
					return
				}
			}
			record, ok := projectAccess(source, grant, raw)
			if !ok {
				return
			}
			record.Position = file.boundary.ID + ":" + strconv.FormatInt(position, 10)
			for _, window := range matched {
				copyRecord := record
				if len(matched) > 1 {
					copyRecord.Data = maps.Clone(record.Data)
				}
				window.visit(copyRecord)
			}
		})
		if gzipFile != nil {
			gzipFile.Close()
		}
		if ctx.Err() == nil && count.bytes < file.boundary.Size {
			fileCoverage.incomplete("日志文件长度发生变化，未能完整读取原有记录；请重新查询")
		}
		cache.remember(key, file, fileCoverage)
		for i, window := range active {
			coverage := window.coverage
			coverage.Bytes += count.bytes
			coverage.Lines += fileCoverage.Lines
			if len(active) > 1 {
				coverage.SharedScan = true
			}
			// Attribute the physical read once, so a caller can sum the new
			// physical counters over the batch. Logical scan counts remain intact.
			if i == 0 {
				coverage.PhysicalBytes += count.bytes
				coverage.PhysicalLines += fileCoverage.Lines
			}
			if fileCoverage.Start != nil {
				coverage.observe(*fileCoverage.Start)
				coverage.observe(*fileCoverage.End)
			}
			for _, reason := range fileCoverage.Reasons {
				coverage.incomplete(reason)
			}
		}
	}
}

func openCaddyJournal(ctx context.Context, start, end time.Time) (io.ReadCloser, func() error, error) {
	// journalctl 249 supports decimal Unix timestamps and JSON output.
	format := func(t time.Time) string {
		return "@" + strconv.FormatInt(t.Unix(), 10) + "." + strconv.FormatInt(int64(t.Nanosecond())+1000000000, 10)[1:]
	}
	cmd := exec.CommandContext(ctx, "journalctl", "-u", "caddy.service", "--no-pager", "--output=json", "--since="+format(start), "--until="+format(end))
	stderr := &caddyJournalDiagnostics{}
	cmd.Stderr = stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err = cmd.Start(); err != nil {
		pipe.Close()
		return nil, nil, err
	}
	return pipe, func() error {
		if err := cmd.Wait(); err != nil {
			return err
		}
		if stderr.denied {
			return errors.New("运行日志读取权限不足")
		}
		return nil
	}, nil
}

type caddyJournalDiagnostics struct {
	denied bool
}

func (d *caddyJournalDiagnostics) Write(data []byte) (int, error) {
	text := strings.ToLower(string(data))
	if strings.Contains(text, "insufficient permissions") || strings.Contains(text, "permission denied") ||
		strings.Contains(text, "not seeing messages from other users") || strings.Contains(text, "no journal files were found") {
		d.denied = true
	}
	return len(data), nil
}

func scanRuntime(ctx context.Context, service *caddyService, source caddySource, grant caddyGrant, start, end time.Time, coverage *caddyCoverage, visit func(caddyRecord)) string {
	reader, wait, err := service.journalReader(ctx, start, end)
	if err != nil {
		coverage.incomplete("无法读取 caddy.service 运行日志，请由运维确认 journalctl 和服务权限")
		return ""
	}
	count := &caddyCountReader{reader: reader}
	digest := sha256.New()
	scanCaddyLines(ctx, count, coverage, func(line []byte, _ int64) {
		raw, ok := caddyDecode(line)
		if !ok {
			coverage.incomplete("运行日志记录无法解析，请由运维核对 journal 输出格式")
			return
		}
		position, _ := raw["__CURSOR"].(string)
		micros, err := strconv.ParseInt(caddyString(raw["__REALTIME_TIMESTAMP"]), 10, 64)
		if err != nil || micros <= 0 {
			coverage.incomplete("运行日志缺少有效记录时间，请由运维核对 journal 输出")
			return
		}
		stamp := time.UnixMicro(micros).UTC()
		if stamp.Before(start) || !stamp.Before(end) {
			return
		}
		if position == "" {
			coverage.incomplete("运行日志缺少记录位置，无法保证续页一致")
			return
		}
		// Hash only the native journal position. Never return it to callers.
		safePosition := caddyHash(position)
		digest.Write([]byte(safePosition))
		record, ok := projectRuntime(source, grant, raw)
		if !ok {
			return
		}
		record.Position = safePosition
		coverage.observe(record.Time)
		visit(record)
	})
	reader.Close()
	if wait() != nil {
		coverage.incomplete("caddy.service 运行日志读取失败，请由运维核对 journal 权限或留存状态")
	}
	coverage.Bytes += count.bytes
	return hex.EncodeToString(digest.Sum(nil))
}

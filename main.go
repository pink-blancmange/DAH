package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"debug/elf"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var webFS embed.FS

//go:embed web/dah-icon.png
var dahIconPNG []byte

var (
	pkgNameRe   = regexp.MustCompile(`^[a-zA-Z0-9._+-]+$`)
	ghRepoRe    = regexp.MustCompile(`^[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+$`)
	hostArch    = detectHostArch()
	kernelMetaI = "linux-image-" + hostArch
	kernelMetaH = "linux-headers-" + hostArch
	kernelHoldP = []string{kernelMetaI, kernelMetaH}
	csrfToken   = generateCSRFToken()
)

func generateCSRFToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func detectHostArch() string {
	if out, err := exec.Command("dpkg", "--print-architecture").Output(); err == nil {
		if a := strings.TrimSpace(string(out)); a != "" {
			return a
		}
	}
	return "amd64"
}

type AppConfig struct {
	AppImageDir string   `json:"appImageDir"`
	DKMSModules []string `json:"dkmsModules"`
	KeepKernels *int     `json:"keepKernels,omitempty"`
	RetryDays   *int     `json:"retryDays,omitempty"`
}

func (c AppConfig) EffectiveRetryDays() int {
	if c.RetryDays == nil {
		return 7
	}
	if *c.RetryDays < 0 {
		return 0
	}
	return *c.RetryDays
}

func (c AppConfig) EffectiveKeepKernels() int {
	if c.KeepKernels == nil {
		return 3
	}
	if *c.KeepKernels < 0 {
		return 0
	}
	return *c.KeepKernels
}

type AppImageMeta struct {
	SourceURL  string `json:"sourceUrl,omitempty"`
	GitHubRepo string `json:"githubRepo,omitempty"`
	Tag        string `json:"tag,omitempty"`
	Title      string `json:"title,omitempty"`
	IconPath   string `json:"iconPath,omitempty"`
	Size       int64  `json:"size,omitempty"`
	ModTime    int64  `json:"modTime,omitempty"`
}

type PackageItem struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Version     string `json:"version,omitempty"`
	NewVersion  string `json:"newVersion,omitempty"`
	Source      string `json:"source"`
	Origin      string `json:"origin,omitempty"`
	Description string `json:"description,omitempty"`
	UpdateState string `json:"updateState,omitempty"`
	UpdateURL   string `json:"updateUrl,omitempty"`
	MenuAdded   bool   `json:"menuAdded,omitempty"`
	Installed   bool   `json:"installed,omitempty"`
	Protected   bool   `json:"protected,omitempty"`
	DesktopApp  bool   `json:"desktopApp,omitempty"`
	Verified    bool   `json:"verified,omitempty"`
	VerifiedBy  string `json:"verifiedBy,omitempty"`
}

type UpdateHealth struct {
	Broken bool     `json:"broken"`
	Issues []string `json:"issues,omitempty"`
}

type UpdatesResponse struct {
	Health           UpdateHealth  `json:"health"`
	CheckedAt        string        `json:"checkedAt"`
	Apt              []PackageItem `json:"apt"`
	CustomRepo       []PackageItem `json:"customRepo"`
	Flatpak          []PackageItem `json:"flatpak"`
	Snap             []PackageItem `json:"snap"`
	AppImage         []PackageItem `json:"appimage"`
	AppImageDir      string        `json:"appImageDir"`
	FlatpakInstalled bool          `json:"flatpakInstalled"`
	FlathubEnabled   bool          `json:"flathubEnabled"`
	SnapInstalled    bool          `json:"snapInstalled"`
	Errors           []string      `json:"errors,omitempty"`
}

type KernelCheck struct {
	Version  string          `json:"version"`
	Branch   string          `json:"branch"`
	Running  bool            `json:"running"`
	Held     bool            `json:"held"`
	ModuleOK map[string]bool `json:"moduleOk"`
	Healthy  bool            `json:"healthy"`
	Issues   []string        `json:"issues,omitempty"`
}

type KernelAvailable struct {
	HasUpdate        bool   `json:"hasUpdate"`
	InstalledMeta    string `json:"installedMeta,omitempty"`
	CandidateMeta    string `json:"candidateMeta,omitempty"`
	CandidateImage   string `json:"candidateImage,omitempty"`
	CandidateHeaders string `json:"candidateHeaders,omitempty"`
	TargetUname      string `json:"targetUname,omitempty"`
	AlreadyStaged    bool   `json:"alreadyStaged"`
	StagedDKMSReady  bool   `json:"stagedDkmsReady"`
}

type KernelReport struct {
	CheckedAt       string          `json:"checkedAt"`
	Arch            string          `json:"arch"`
	JobRunning      bool            `json:"jobRunning"`
	JobLabel        string          `json:"jobLabel,omitempty"`
	Privilege       PrivilegeInfo   `json:"privilege"`
	DKMSAvailable   bool            `json:"dkmsAvailable"`
	RunningKernel   string          `json:"runningKernel"`
	RunningBranch   string          `json:"runningBranch"`
	AllowedBranch   string          `json:"allowedBranch"`
	BranchHeld      bool            `json:"branchHeld"`
	HeldPackages    []string        `json:"heldPackages,omitempty"`
	HeldKernel      string          `json:"heldKernel,omitempty"`
	TrackedModules  []string        `json:"trackedModules"`
	ConfiguredMods  []string        `json:"configuredModules"`
	AllHealthy      bool            `json:"allHealthy"`
	Kernels         []KernelCheck   `json:"kernels"`
	Available       KernelAvailable `json:"available"`
	Flagged         []string        `json:"flagged,omitempty"`
	Errors          []string        `json:"errors,omitempty"`
}

type ActionRequest struct {
	Action  string `json:"action"`
	Source  string `json:"source"`
	Target  string `json:"target"`
	Replace string `json:"replace,omitempty"`
	Extra   string `json:"extra,omitempty"`
}

type JobState struct {
	mu      sync.Mutex
	Running bool
	Label   string
	Lines   []string
	Subs    map[chan string]struct{}
	cancel  context.CancelFunc
}

func (j *JobState) start(label string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.Running {
		return false
	}
	j.Running = true
	j.Label = label
	j.Lines = nil
	return true
}

func (j *JobState) appendLine(line string) {
	j.mu.Lock()
	j.Lines = append(j.Lines, line)
	if len(j.Lines) > 2000 {
		j.Lines = j.Lines[len(j.Lines)-2000:]
	}
	for ch := range j.Subs {
		select {
		case ch <- line:
		default:
		}
	}
	j.mu.Unlock()
}

func (j *JobState) finish(finalMsg string) {
	j.mu.Lock()
	if finalMsg != "" {
		j.Lines = append(j.Lines, finalMsg)
	}
	j.Running = false
	j.cancel = nil
	for ch := range j.Subs {
		if finalMsg != "" {
			select {
			case ch <- finalMsg:
			default:
			}
		}
		close(ch)
		delete(j.Subs, ch)
	}
	j.mu.Unlock()
}

func (j *JobState) subscribe() ([]string, bool, chan string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	snap := append([]string(nil), j.Lines...)
	if !j.Running {
		return snap, false, nil
	}
	ch := make(chan string, 256)
	if j.Subs == nil {
		j.Subs = map[chan string]struct{}{}
	}
	j.Subs[ch] = struct{}{}
	return snap, true, ch
}

func (j *JobState) unsubscribe(ch chan string) {
	if ch == nil {
		return
	}
	j.mu.Lock()
	if _, ok := j.Subs[ch]; ok {
		delete(j.Subs, ch)
		close(ch)
	}
	j.mu.Unlock()
}

var (
	activeJob   JobState
	kernelMu    sync.RWMutex
	lastKernel  KernelReport
	ioStateMu   sync.RWMutex
	httpClient  = &http.Client{Timeout: 8 * time.Second}
	safeBaseRe  = regexp.MustCompile(`(?i)^[A-Za-z0-9._+-]+\.appimage$`)
)

func findDKMS() string {
	if p, err := exec.LookPath("dkms"); err == nil && p != "" {
		return p
	}
	for _, cand := range []string{"/usr/sbin/dkms", "/sbin/dkms"} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

func hasCmd(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

type PrivilegeInfo struct {
	Mode      string `json:"mode"` // "root" | "sudo-nopasswd" | "pkexec" | "none"
	Available bool   `json:"available"`
	Hint      string `json:"hint,omitempty"`
}

func detectPrivilegeInfo() PrivilegeInfo {
	if os.Geteuid() == 0 {
		return PrivilegeInfo{Mode: "root", Available: true}
	}
	if hasCmd("sudo") {
		if _, err := runShort(context.Background(), 3*time.Second, "sudo", "-n", "true"); err == nil {
			return PrivilegeInfo{Mode: "sudo-nopasswd", Available: true}
		}
	}
	if hasCmd("pkexec") {
		return PrivilegeInfo{Mode: "pkexec", Available: true}
	}
	user := os.Getenv("USER")
	if user == "" {
		user = "<user>"
	}
	return PrivilegeInfo{
		Mode:      "none",
		Available: false,
		Hint:      fmt.Sprintf("No passwordless sudo or pkexec detected. Add /etc/sudoers.d/dah-%s with NOPASSWD for apt-get/dpkg/dkms/apt-mark/grub-reboot/systemctl, or install policykit-1.", user),
	}
}

func privilegePrefix() []string {
	if os.Geteuid() == 0 {
		return nil
	}
	if hasCmd("sudo") {
		if _, err := runShort(context.Background(), 3*time.Second, "sudo", "-n", "true"); err == nil {
			return []string{"sudo", "-n"}
		}
	}
	if hasCmd("pkexec") {
		return []string{"pkexec"}
	}
	return nil
}

func needsRoot() bool {
	return os.Geteuid() != 0
}

func wrapPrivilegedScript(script string) (string, []string, error) {
	script = "export DEBIAN_FRONTEND=noninteractive\n" + script
	if !needsRoot() {
		return "sh", []string{"-c", script}, nil
	}
	priv := privilegePrefix()
	if len(priv) == 0 {
		return "", nil, errors.New("root privileges required: configure passwordless sudo or install pkexec (policykit-1)")
	}
	args := append(append([]string(nil), priv[1:]...), "sh", "-c", script)
	return priv[0], args, nil
}

func wrapPrivilegedCmd(cmd string, cmdArgs ...string) (string, []string, error) {
	if !needsRoot() {
		return cmd, cmdArgs, nil
	}
	priv := privilegePrefix()
	if len(priv) == 0 {
		return "", nil, errors.New("root privileges required: configure passwordless sudo or install pkexec (policykit-1)")
	}
	args := append(append([]string(nil), priv[1:]...), cmd)
	args = append(args, cmdArgs...)
	return priv[0], args, nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".dah-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func configFilePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "dah", "config.json")
}

func stateFilePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "dah", "appimages.json")
}

func appImageIconsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "dah", "icons")
}

func safeAppImageBase(target string) (string, string, error) {
	base := filepath.Base(strings.TrimSpace(target))
	if base == "" || base == "." || base == "/" || !strings.HasSuffix(strings.ToLower(base), ".appimage") || !safeBaseRe.MatchString(base) {
		return "", "", errors.New("invalid AppImage name")
	}
	dir, err := filepath.Abs(appImageDir())
	if err != nil {
		return "", "", err
	}
	full := filepath.Join(dir, base)
	rel, err := filepath.Rel(dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", "", errors.New("AppImage path escapes configured directory")
	}
	return base, full, nil
}

func extractAppImageComment(appImagePath, fallback string) string {
	tmpDir, err := os.MkdirTemp("", "dah-ai-desc-*")
	if err != nil {
		return fallback
	}
	defer os.RemoveAll(tmpDir)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, appImagePath, "--appimage-extract", "*.desktop")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		return fallback
	}

	matches, _ := filepath.Glob(filepath.Join(tmpDir, "squashfs-root", "*.desktop"))
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Comment=") {
				comment := strings.TrimSpace(strings.TrimPrefix(line, "Comment="))
				if comment != "" {
					return strings.ReplaceAll(comment, "\n", " ")
				}
			}
		}
	}
	return fallback
}

func desktopFilePath(appImageName string) string {
	home, _ := os.UserHomeDir()
	base := strings.TrimSuffix(filepath.Base(appImageName), filepath.Ext(appImageName))
	clean := regexp.MustCompile(`[^a-zA-Z0-9._-]+`).ReplaceAllString(base, "-")
	return filepath.Join(home, ".local", "share", "applications", "dah-appimage-"+strings.ToLower(clean)+".desktop")
}

func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

func normalizeModules(mods []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range mods {
		clean := strings.ToLower(strings.TrimSpace(m))
		if clean == "" || !pkgNameRe.MatchString(clean) {
			continue
		}
		if strings.HasPrefix(clean, "broadcom-sta") {
			clean = "wl"
		}
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out
}

func refreshDesktopDatabase() {
	home, _ := os.UserHomeDir()
	appsDir := filepath.Join(home, ".local", "share", "applications")
	if hasCmd("update-desktop-database") {
		_ = exec.Command("update-desktop-database", appsDir).Run()
	}
}

func handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	start := expandHome(r.URL.Query().Get("start"))
	if start == "" {
		start = loadConfig().AppImageDir
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "No local desktop display detected (type the path manually when using DAH remotely)."})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	desktop := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP"))
	var cmd *exec.Cmd
	if strings.Contains(desktop, "kde") && hasCmd("kdialog") {
		cmd = exec.CommandContext(ctx, "kdialog", "--getexistingdirectory", start)
	} else if hasCmd("zenity") {
		cmd = exec.CommandContext(ctx, "zenity", "--file-selection", "--directory", "--filename="+start+"/", "--title=Select AppImages Folder")
	} else if hasCmd("kdialog") {
		cmd = exec.CommandContext(ctx, "kdialog", "--getexistingdirectory", start)
	} else {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "Install zenity or kdialog to use the folder picker, or type the path manually."})
		return
	}

	out, err := cmd.Output()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	picked := strings.TrimSpace(string(out))
	if picked == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": picked, "cancelled": false})
}

func loadConfig() AppConfig {
	home, _ := os.UserHomeDir()
	cfg := AppConfig{
		AppImageDir: filepath.Join(home, "Applications"),
	}
	if b, err := os.ReadFile(configFilePath()); err == nil {
		var disk AppConfig
		if json.Unmarshal(b, &disk) == nil {
			if strings.TrimSpace(disk.AppImageDir) != "" {
				cfg.AppImageDir = expandHome(disk.AppImageDir)
			}
			cfg.DKMSModules = normalizeModules(disk.DKMSModules)
			cfg.KeepKernels = disk.KeepKernels
			cfg.RetryDays = disk.RetryDays
		}
	}
	_ = os.MkdirAll(cfg.AppImageDir, 0o755)
	return cfg
}

func saveConfig(cfg AppConfig) error {
	existing := loadConfig()
	if strings.TrimSpace(cfg.AppImageDir) != "" {
		dir := expandHome(cfg.AppImageDir)
		absDir, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(absDir, 0o755); err != nil {
			return err
		}
		existing.AppImageDir = absDir
	}
	if cfg.DKMSModules != nil {
		existing.DKMSModules = normalizeModules(cfg.DKMSModules)
	}
	if cfg.RetryDays != nil {
		v := *cfg.RetryDays
		if v < 0 {
			v = 0
		}
		existing.RetryDays = &v
	}
	if cfg.KeepKernels != nil {
		v := *cfg.KeepKernels
		if v < 0 {
			v = 0
		}
		existing.KeepKernels = &v
	}
	b, _ := json.MarshalIndent(existing, "", "  ")
	return atomicWriteFile(configFilePath(), b, 0o644)
}

func appImageDir() string {
	return loadConfig().AppImageDir
}

func loadAppImageMeta() map[string]AppImageMeta {
	ioStateMu.RLock()
	defer ioStateMu.RUnlock()
	m := map[string]AppImageMeta{}
	if b, err := os.ReadFile(stateFilePath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveAppImageMeta(m map[string]AppImageMeta) {
	ioStateMu.Lock()
	defer ioStateMu.Unlock()
	b, _ := json.MarshalIndent(m, "", "  ")
	_ = atomicWriteFile(stateFilePath(), b, 0o644)
}

func runShort(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8", "LANG=C.UTF-8", "DEBIAN_FRONTEND=noninteractive")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l != "" {
			return l
		}
	}
	return s
}

func kernelBranchOf(kver string) string {
	parts := strings.SplitN(strings.TrimSpace(kver), ".", 3)
	if len(parts) < 2 {
		return ""
	}
	minStr := parts[1]
	for i, r := range minStr {
		if r < '0' || r > '9' {
			minStr = minStr[:i]
			break
		}
	}
	if parts[0] == "" || minStr == "" {
		return ""
	}
	return parts[0] + "." + minStr
}

func isKernelAtLeast612(kver string) bool {
	parts := strings.SplitN(kver, ".", 3)
	if len(parts) < 2 {
		return false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minStr := parts[1]
	for i, r := range minStr {
		if r < '0' || r > '9' {
			minStr = minStr[:i]
			break
		}
	}
	min, err2 := strconv.Atoi(minStr)
	if err1 != nil || err2 != nil {
		return false
	}
	return maj > 6 || (maj == 6 && min >= 12)
}

func parseDesktopFields(path string) (name string, icon string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	inDesktopEntry := false
	var fallbackName string
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inDesktopEntry = (line == "[Desktop Entry]")
			continue
		}
		if !inDesktopEntry {
			continue
		}
		if strings.HasPrefix(line, "Name=") && name == "" {
			name = strings.TrimSpace(strings.TrimPrefix(line, "Name="))
		} else if strings.HasPrefix(line, "Name[en") && fallbackName == "" {
			if eq := strings.IndexByte(line, '='); eq != -1 {
				fallbackName = strings.TrimSpace(line[eq+1:])
			}
		} else if strings.HasPrefix(line, "Icon=") && icon == "" {
			icon = strings.TrimSpace(strings.TrimPrefix(line, "Icon="))
		}
	}
	if name == "" {
		name = fallbackName
	}
	return name, icon
}

func parseDesktopName(path string) string {
	n, _ := parseDesktopFields(path)
	return n
}

func cleanAppImageTitle(filename string) string {
	base := filename
	if idx := strings.LastIndex(strings.ToLower(base), ".appimage"); idx != -1 {
		base = base[:idx]
	}
	reTrim := regexp.MustCompile(`(?i)([-_](v?[0-9]+(\.[0-9]+)+.*|x86_64|amd64|aarch64|arm64|linux|appimage|portable|release))+$`)
	cleaned := reTrim.ReplaceAllString(base, "")
	cleaned = strings.ReplaceAll(cleaned, "-", " ")
	cleaned = strings.ReplaceAll(cleaned, "_", " ")
	words := strings.Fields(cleaned)
	for i, w := range words {
		if len(w) > 0 && w == strings.ToLower(w) {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	res := strings.Join(words, " ")
	if res == "" {
		return base
	}
	return res
}

func findAppImageSquashOffset(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return -1
	}
	defer f.Close()
	buf := make([]byte, 4*1024*1024)
	n, err := io.ReadFull(f, buf)
	if err != nil && n < 64 {
		return -1
	}
	const minOff = 32768
	if n <= minOff {
		return -1
	}
	if idx := bytes.Index(buf[minOff:n], []byte("hsqs")); idx >= 0 {
		return int64(minOff + idx)
	}
	return -1
}

func inspectAppImageMetadata(ctx context.Context, fullPath string, baseName string) (title string, savedIcon string) {
	tmpDir, err := os.MkdirTemp("", "dah-ai-*")
	if err != nil {
		return cleanAppImageTitle(baseName), ""
	}
	defer os.RemoveAll(tmpDir)

	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	squashRoot := filepath.Join(tmpDir, "squashfs-root")
	extractedViaUnsquash := false
	if hasCmd("unsquashfs") {
		if off := findAppImageSquashOffset(fullPath); off > 0 {
			ucmd := exec.CommandContext(cctx, "unsquashfs", "-no-progress", "-f", "-o", strconv.FormatInt(off, 10), "-d", squashRoot, fullPath, "*.desktop", "usr/share/applications/*.desktop", ".DirIcon", "*.png", "*.svg", "usr/share/icons/*")
			if ucmd.Run() == nil {
				extractedViaUnsquash = true
			}
		}
	}

	if !extractedViaUnsquash {
		_ = os.Chmod(fullPath, 0o755)
		for _, pat := range []string{"*.desktop", "usr/share/applications/*.desktop", ".DirIcon", "*.png", "*.svg", "usr/share/icons/*"} {
			cmd := exec.CommandContext(cctx, fullPath, "--appimage-extract", pat)
			cmd.Dir = tmpDir
			_ = cmd.Run()
		}
		dirIconPath := filepath.Join(squashRoot, ".DirIcon")
		if info, lerr := os.Lstat(dirIconPath); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			if linkDest, rerr := os.Readlink(dirIconPath); rerr == nil {
				relTarget := strings.TrimPrefix(filepath.Clean(linkDest), "/")
				if relTarget != "" && !strings.HasPrefix(relTarget, "..") {
					cmd := exec.CommandContext(cctx, fullPath, "--appimage-extract", relTarget)
					cmd.Dir = tmpDir
					_ = cmd.Run()
				}
			}
		}
	}

	var desktopFile string
	if matches, _ := filepath.Glob(filepath.Join(squashRoot, "*.desktop")); len(matches) > 0 {
		desktopFile = matches[0]
	} else if matches, _ := filepath.Glob(filepath.Join(squashRoot, "usr", "share", "applications", "*.desktop")); len(matches) > 0 {
		desktopFile = matches[0]
	}

	var iconKey string
	if desktopFile != "" {
		title, iconKey = parseDesktopFields(desktopFile)
	}
	if title == "" {
		title = cleanAppImageTitle(baseName)
	}

	if !extractedViaUnsquash && iconKey != "" {
		for _, pat := range []string{iconKey + ".png", iconKey + ".svg", "usr/share/icons/**/" + iconKey + ".png", "usr/share/icons/**/" + iconKey + ".svg"} {
			icmd := exec.CommandContext(cctx, fullPath, "--appimage-extract", pat)
			icmd.Dir = tmpDir
			_ = icmd.Run()
		}
	}

	_ = os.MkdirAll(appImageIconsDir(), 0o755)
	cleanStem := strings.ToLower(regexp.MustCompile(`[^a-zA-Z0-9._-]+`).ReplaceAllString(strings.TrimSuffix(baseName, filepath.Ext(baseName)), "-"))

	var bestData []byte
	var bestExt string
	bestScore := -1

	_ = filepath.WalkDir(squashRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		low := strings.ToLower(d.Name())
		if d.Name() != ".DirIcon" && !strings.HasSuffix(low, ".png") && !strings.HasSuffix(low, ".svg") {
			return nil
		}
		realSrc := p
		if info, lerr := os.Lstat(p); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			if linkDest, rerr := os.Readlink(p); rerr == nil {
				cand := filepath.Join(filepath.Dir(p), linkDest)
				if _, serr := os.Stat(cand); serr == nil {
					realSrc = cand
				}
			}
		}
		data, rerr := os.ReadFile(realSrc)
		if rerr != nil || len(data) == 0 {
			return nil
		}
		ext := ".png"
		isSVG := bytes.HasPrefix(bytes.TrimSpace(data), []byte("<svg")) || strings.HasSuffix(low, ".svg")
		if isSVG {
			ext = ".svg"
		}
		score := len(data)
		if d.Name() == ".DirIcon" {
			score += 10_000_000
		} else if iconKey != "" && strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())) == iconKey {
			score += 5_000_000
		}
		if isSVG {
			score += 2_000_000
		}
		if score > bestScore {
			bestScore = score
			bestData = data
			bestExt = ext
		}
		return nil
	})

	if len(bestData) > 0 {
		destIcon := filepath.Join(appImageIconsDir(), cleanStem+bestExt)
		if os.WriteFile(destIcon, bestData, 0o644) == nil {
			savedIcon = destIcon
		}
	}

	return title, savedIcon
}

var (
	titleCacheMu sync.RWMutex
	titleCache   map[string]string
	titleCacheAt time.Time
)

func loadAppTitleMap(ctx context.Context) map[string]string {
	titleCacheMu.RLock()
	if titleCache != nil && time.Since(titleCacheAt) < 5*time.Minute {
		m := titleCache
		titleCacheMu.RUnlock()
		return m
	}
	titleCacheMu.RUnlock()

	titles := map[string]string{}

	var yamlStreams []io.ReadCloser
	if matches, err := filepath.Glob("/var/lib/apt/lists/*Components*.yml.gz"); err == nil {
		for _, gzPath := range matches {
			if f, err := os.Open(gzPath); err == nil {
				if gr, err := gzip.NewReader(f); err == nil {
					yamlStreams = append(yamlStreams, gr)
				} else {
					f.Close()
				}
			}
		}
	}
	if hasCmd("xzcat") {
		if matches, err := filepath.Glob("/var/lib/apt/lists/*Components*.yml.xz"); err == nil {
			for _, xzPath := range matches {
				cmd := exec.CommandContext(ctx, "xzcat", xzPath)
				if out, err := cmd.Output(); err == nil {
					yamlStreams = append(yamlStreams, io.NopCloser(bytes.NewReader(out)))
				}
			}
		}
	}
	for _, rdr := range yamlStreams {
		scanner := bufio.NewScanner(rdr)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var curPkg, curName string
		inNameBlock := false
		flushEntry := func() {
			if curPkg != "" && curName != "" {
				if _, exists := titles[curPkg]; !exists {
					titles[curPkg] = curName
				}
			}
			curPkg, curName = "", ""
			inNameBlock = false
		}
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "---") {
				flushEntry()
				continue
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "Package:") {
				curPkg = strings.TrimSpace(strings.TrimPrefix(trimmed, "Package:"))
				inNameBlock = false
			} else if trimmed == "Name:" {
				inNameBlock = true
			} else if inNameBlock && strings.HasPrefix(trimmed, "C:") {
				curName = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "C:")), `"'`)
				inNameBlock = false
			} else if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "-") {
				inNameBlock = false
			}
		}
		flushEntry()
		rdr.Close()
	}

	var desktopFiles []string
	desktopNames := map[string]string{}
	for _, dir := range []string{"/usr/share/applications", "/usr/local/share/applications"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".desktop") {
				full := filepath.Join(dir, e.Name())
				if dn := parseDesktopName(full); dn != "" {
					desktopFiles = append(desktopFiles, full)
					desktopNames[full] = dn
					basePkg := strings.TrimSuffix(e.Name(), ".desktop")
					if basePkg != "" && titles[basePkg] == "" {
						titles[basePkg] = dn
					}
				}
			}
		}
	}
	if len(desktopFiles) > 0 && hasCmd("dpkg-query") {
		args := append([]string{"-S"}, desktopFiles...)
		if out, err := runShort(ctx, 10*time.Second, "dpkg-query", args...); err == nil {
			for _, line := range strings.Split(out, "\n") {
				parts := strings.SplitN(line, ":", 2)
				if len(parts) != 2 {
					continue
				}
				pkg := strings.TrimSpace(strings.Split(parts[0], ",")[0])
				file := strings.TrimSpace(parts[1])
				if dn, ok := desktopNames[file]; ok && pkg != "" {
					titles[pkg] = dn
				}
			}
		}
	}

	if entries, err := os.ReadDir("/var/lib/snapd/desktop/applications"); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".desktop") {
				full := filepath.Join("/var/lib/snapd/desktop/applications", e.Name())
				if dn := parseDesktopName(full); dn != "" {
					snapName := strings.SplitN(e.Name(), "_", 2)[0]
					if snapName != "" {
						titles["snap:"+snapName] = dn
					}
				}
			}
		}
	}

	titleCacheMu.Lock()
	titleCache = titles
	titleCacheAt = time.Now()
	titleCacheMu.Unlock()
	return titles
}

func readAppImageUpdateInfo(path string) string {
	f, err := elf.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sec := f.Section(".upd_info")
	if sec == nil {
		return ""
	}
	data, err := sec.Data()
	if err != nil {
		return ""
	}
	if idx := bytes.IndexByte(data, 0); idx != -1 {
		data = data[:idx]
	}
	return strings.TrimSpace(string(data))
}

func queryGitHubRelease(ctx context.Context, owner, repo, pattern, localName, savedTag string) (state, origin, newVer, dlURL string) {
	origin = "github:" + owner + "/" + repo
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", owner, repo)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := httpClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		if resp != nil {
			resp.Body.Close()
		}
		return "up-to-date", origin, "", ""
	}
	defer resp.Body.Close()

	var rel struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&rel) != nil {
		return "up-to-date", origin, "", ""
	}
	for _, a := range rel.Assets {
		low := strings.ToLower(a.Name)
		if !strings.HasSuffix(low, ".appimage") {
			continue
		}
		matched := false
		if pattern != "" {
			matched, _ = filepath.Match(pattern, a.Name)
		}
		isArm := strings.Contains(low, "arm") || strings.Contains(low, "aarch64")
		archMatch := (hostArch == "amd64" && (strings.Contains(low, "x86_64") || strings.Contains(low, "amd64") || !isArm)) ||
			(hostArch == "arm64" && (strings.Contains(low, "aarch64") || strings.Contains(low, "arm64")))
		if matched || archMatch {
			if a.Name != localName && (savedTag == "" || savedTag != rel.TagName) {
				return "update-available", origin, rel.TagName + " (" + a.Name + ")", a.BrowserDownloadURL
			}
			return "up-to-date", origin, rel.TagName, ""
		}
	}
	return "up-to-date", origin, rel.TagName, ""
}

func checkSingleAppImageUpdate(ctx context.Context, path, name string, info os.FileInfo, saved AppImageMeta) (state, origin, newVer, dlURL string) {
	upd := readAppImageUpdateInfo(path)

	if saved.GitHubRepo != "" && strings.Contains(saved.GitHubRepo, "/") {
		parts := strings.SplitN(saved.GitHubRepo, "/", 2)
		return queryGitHubRelease(ctx, parts[0], parts[1], "", name, saved.Tag)
	}

	if strings.HasPrefix(upd, "gh-releases-zsync|") {
		parts := strings.Split(upd, "|")
		if len(parts) >= 5 {
			pattern := strings.TrimSuffix(parts[4], ".zsync")
			return queryGitHubRelease(ctx, parts[1], parts[2], pattern, name, saved.Tag)
		}
	}

	if strings.HasPrefix(upd, "zsync|") {
		rawZsync := strings.TrimSpace(strings.TrimPrefix(upd, "zsync|"))
		targetURL := strings.TrimSuffix(rawZsync, ".zsync")
		if u, err := url.Parse(targetURL); err == nil && u.Host != "" {
			origin = u.Host
			req, _ := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
			if resp, err := httpClient.Do(req); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 && info != nil && resp.ContentLength > 0 && resp.ContentLength != info.Size() {
					return "update-available", origin, fmt.Sprintf("%.1f MB", float64(resp.ContentLength)/(1024*1024)), targetURL
				}
				return "up-to-date", origin, "", ""
			}
		}
	}

	if saved.SourceURL != "" {
		if u, err := url.Parse(saved.SourceURL); err == nil && u.Host != "" {
			origin = u.Host
			req, _ := http.NewRequestWithContext(ctx, http.MethodHead, saved.SourceURL, nil)
			if resp, err := httpClient.Do(req); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 && info != nil && resp.ContentLength > 0 && resp.ContentLength != info.Size() {
					return "update-available", origin, fmt.Sprintf("%.1f MB", float64(resp.ContentLength)/(1024*1024)), saved.SourceURL
				}
				return "up-to-date", origin, "", ""
			}
		}
	}

	return "no-metadata", "local file", "", ""
}

func fetchAppImages(ctx context.Context, checkRemote bool) []PackageItem {
	dir := appImageDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	metaMap := loadAppImageMeta()
	metaDirty := false
	var items []PackageItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".appimage") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		info, _ := e.Info()
		sizeStr := ""
		var sz, mt int64
		if info != nil {
			sz = info.Size()
			mt = info.ModTime().Unix()
			sizeStr = fmt.Sprintf("%.1f MB", float64(sz)/(1024*1024))
		}

		saved := metaMap[name]
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		if saved.Title == "" || saved.Title == stem || (info != nil && (saved.Size != sz || saved.ModTime != mt)) {
			extractedTitle, extractedIcon := inspectAppImageMetadata(ctx, fullPath, name)
			saved.Title = extractedTitle
			if extractedIcon != "" {
				saved.IconPath = extractedIcon
			}
			saved.Size = sz
			saved.ModTime = mt
			metaMap[name] = saved
			metaDirty = true
		}

		state, origin, newVer, dlURL := "no-metadata", "local file", "", ""
		if checkRemote {
			rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
			state, origin, newVer, dlURL = checkSingleAppImageUpdate(rctx, fullPath, name, info, saved)
			rcancel()
		} else {
			if saved.GitHubRepo != "" {
				origin = "github:" + saved.GitHubRepo
				state = "up-to-date"
			} else if saved.SourceURL != "" {
				if u, err := url.Parse(saved.SourceURL); err == nil && u.Host != "" {
					origin = u.Host
				} else {
					origin = "tracked URL"
				}
				state = "up-to-date"
			} else if readAppImageUpdateInfo(fullPath) != "" {
				state = "up-to-date"
			}
		}
		_, desktopErr := os.Stat(desktopFilePath(name))
		aiTitle := saved.Title
		if desktopErr == nil {
			if dn := parseDesktopName(desktopFilePath(name)); dn != "" && dn != stem {
				aiTitle = dn
			}
		}
		if aiTitle == "" {
			aiTitle = cleanAppImageTitle(name)
		}
		items = append(items, PackageItem{
			Name:        name,
			Title:       aiTitle,
			Version:     sizeStr,
			NewVersion:  newVer,
			Source:      "appimage",
			Origin:      origin,
			Description: fullPath,
			UpdateState: state,
			UpdateURL:   dlURL,
			MenuAdded:   desktopErr == nil,
			Installed:   true,
		})
	}
	if metaDirty {
		saveAppImageMeta(metaMap)
	}
	return items
}

func isFlathubEnabled(ctx context.Context) bool {
	if !hasCmd("flatpak") {
		return false
	}
	out, err := runShort(ctx, 10*time.Second, "flatpak", "remotes", "--columns=name")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.EqualFold(strings.TrimSpace(line), "flathub") {
			return true
		}
	}
	return false
}

func getHeldPackages(ctx context.Context) map[string]bool {
	held := map[string]bool{}
	if !hasCmd("apt-mark") {
		return held
	}
	out, err := runShort(ctx, 10*time.Second, "apt-mark", "showhold")
	if err != nil && strings.TrimSpace(out) == "" {
		return held
	}
	for _, line := range strings.Split(out, "\n") {
		name := strings.TrimSpace(line)
		if name != "" {
			held[name] = true
		}
	}
	return held
}

func setKernelHold(ctx context.Context, hold bool) error {
	if !hasCmd("apt-mark") {
		return errors.New("apt-mark not found")
	}
	verb := "unhold"
	if hold {
		verb = "hold"
	}
	bin, args, err := wrapPrivilegedCmd("apt-mark", append([]string{verb}, kernelHoldP...)...)
	if err != nil {
		return err
	}
	_, err = runShort(ctx, 15*time.Second, bin, args...)
	return err
}

func detectAvailableKernel(ctx context.Context, runningKernel string, kernels []KernelCheck) KernelAvailable {
	var avail KernelAvailable
	if !hasCmd("apt-cache") {
		return avail
	}
	out, err := runShort(ctx, 15*time.Second, "apt-cache", "policy", kernelMetaI)
	if err != nil && strings.TrimSpace(out) == "" {
		return avail
	}
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "Installed:") {
			v := strings.TrimSpace(strings.TrimPrefix(t, "Installed:"))
			if v != "(none)" {
				avail.InstalledMeta = v
			}
		} else if strings.HasPrefix(t, "Candidate:") {
			v := strings.TrimSpace(strings.TrimPrefix(t, "Candidate:"))
			if v != "(none)" {
				avail.CandidateMeta = v
			}
		}
	}

	if avail.CandidateMeta != "" {
		showOut, err := runShort(ctx, 15*time.Second, "apt-cache", "show", kernelMetaI+"="+avail.CandidateMeta)
		if err == nil {
			reDep := regexp.MustCompile(`linux-image-([0-9]+\.[0-9]+\.[0-9]+[^\s,)]*-` + regexp.QuoteMeta(hostArch) + `)`)
			if m := reDep.FindStringSubmatch(showOut); len(m) == 2 {
				avail.TargetUname = m[1]
				avail.CandidateImage = "linux-image-" + m[1]
				avail.CandidateHeaders = "linux-headers-" + m[1]
			}
		}
	}

	if avail.TargetUname != "" && avail.TargetUname != runningKernel {
		avail.HasUpdate = true
		for _, k := range kernels {
			if k.Version == avail.TargetUname {
				avail.AlreadyStaged = true
				avail.StagedDKMSReady = k.Healthy
				break
			}
		}
	} else if avail.InstalledMeta != "" && avail.CandidateMeta != "" && avail.InstalledMeta != avail.CandidateMeta {
		avail.HasUpdate = true
	}

	return avail
}

func evaluateKernelsAndDKMS(ctx context.Context, autoHold bool) KernelReport {
	activeJob.mu.Lock()
	jobRunning := activeJob.Running
	jobLabel := activeJob.Label
	activeJob.mu.Unlock()
	if jobRunning {
		autoHold = false
	}

	cfg := loadConfig()
	dkmsBin := findDKMS()
	dkmsOK := dkmsBin != ""
	rep := KernelReport{
		CheckedAt:      time.Now().Format("2006-01-02 15:04:05"),
		Arch:           hostArch,
		JobRunning:     jobRunning,
		JobLabel:       jobLabel,
		Privilege:      detectPrivilegeInfo(),
		DKMSAvailable:  dkmsOK,
		AllowedBranch:  ">=6.12",
		ConfiguredMods: cfg.DKMSModules,
		AllHealthy:     true,
	}

	if out, err := runShort(ctx, 5*time.Second, "uname", "-r"); err == nil {
		rep.RunningKernel = strings.TrimSpace(out)
		rep.RunningBranch = kernelBranchOf(rep.RunningKernel)
	}

	held := getHeldPackages(ctx)
	for pkg := range held {
		if strings.HasPrefix(pkg, "linux-image-") || strings.HasPrefix(pkg, "linux-headers-") {
			rep.HeldPackages = append(rep.HeldPackages, pkg)
		}
	}
	sort.Strings(rep.HeldPackages)
	rep.BranchHeld = held[kernelMetaI] || held[kernelMetaH]

	modInstalled := map[string]map[string]bool{}
	detectedModsSet := map[string]bool{}
	if dkmsBin != "" {
		out, err := runShort(ctx, 15*time.Second, dkmsBin, "status")
		if err != nil && strings.TrimSpace(out) == "" {
			rep.Errors = append(rep.Errors, "dkms status: "+firstLine(err.Error()))
		}
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var status string
			left := line
			if idx := strings.LastIndex(line, ":"); idx != -1 {
				left = strings.TrimSpace(line[:idx])
				status = strings.TrimSpace(line[idx+1:])
			}
			parts := strings.Split(left, ",")
			if len(parts) < 2 {
				continue
			}
			modPart := strings.TrimSpace(parts[0])
			modName := modPart
			if slash := strings.Index(modPart, "/"); slash != -1 {
				modName = strings.TrimSpace(modPart[:slash])
			}
			kver := strings.TrimSpace(parts[1])
			lowMod := strings.ToLower(modName)
			if strings.HasPrefix(lowMod, "nvidia") {
				lowMod = "nvidia"
			} else if strings.HasPrefix(lowMod, "broadcom-sta") || lowMod == "wl" {
				lowMod = "wl"
			}
			if lowMod != "" {
				detectedModsSet[lowMod] = true
			}
			if strings.EqualFold(status, "installed") && kver != "" && lowMod != "" {
				if modInstalled[kver] == nil {
					modInstalled[kver] = map[string]bool{}
				}
				modInstalled[kver][lowMod] = true
			}
		}
	}

	var trackedMods []string
	if len(cfg.DKMSModules) > 0 {
		trackedMods = append(trackedMods, cfg.DKMSModules...)
	} else {
		for m := range detectedModsSet {
			trackedMods = append(trackedMods, m)
		}
		sort.Strings(trackedMods)
	}
	rep.TrackedModules = trackedMods

	versionsSet := map[string]bool{}
	if rep.RunningKernel != "" {
		versionsSet[rep.RunningKernel] = true
	}
	if entries, err := os.ReadDir("/lib/modules"); err == nil {
		for _, e := range entries {
			if e.IsDir() && strings.TrimSpace(e.Name()) != "" {
				versionsSet[e.Name()] = true
			}
		}
	}
	for k := range modInstalled {
		versionsSet[k] = true
	}

	var versions []string
	for k := range versionsSet {
		versions = append(versions, k)
	}
	sort.Strings(versions)

	for _, kver := range versions {
		modStatus := map[string]bool{}
		var issues []string
		for _, mod := range trackedMods {
			ok := modInstalled[kver][mod]
			modStatus[mod] = ok
			if !ok {
				issues = append(issues, mod+" DKMS missing")
			}
		}
		if !isKernelAtLeast612(kver) {
			issues = append(issues, "below 6.12")
		}

		healthy := len(issues) == 0
		if !healthy {
			rep.AllHealthy = false
			rep.Flagged = append(rep.Flagged, fmt.Sprintf("%s (%s)", kver, strings.Join(issues, ", ")))
			if autoHold && !rep.BranchHeld {
				if err := setKernelHold(ctx, true); err == nil {
					rep.BranchHeld = true
				}
			}
		}

		kHeld := held["linux-image-"+kver] || held["linux-headers-"+kver]
		if kHeld && rep.HeldKernel == "" {
			rep.HeldKernel = kver
		}

		rep.Kernels = append(rep.Kernels, KernelCheck{
			Version:  kver,
			Branch:   kernelBranchOf(kver),
			Running:  kver == rep.RunningKernel,
			Held:     kHeld,
			ModuleOK: modStatus,
			Healthy:  healthy,
			Issues:   issues,
		})
	}

	rep.Available = detectAvailableKernel(ctx, rep.RunningKernel, rep.Kernels)
	if rep.BranchHeld && rep.HeldKernel == "" {
		if rep.RunningKernel != "" {
			rep.HeldKernel = rep.RunningKernel
		} else if rep.Available.InstalledMeta != "" {
			rep.HeldKernel = rep.Available.InstalledMeta
		}
	}

	kernelMu.Lock()
	lastKernel = rep
	kernelMu.Unlock()
	return rep
}

func autoHoldEnabled() bool {
	v := strings.TrimSpace(os.Getenv("DAH_AUTO_HOLD"))
	return v == "1" || strings.EqualFold(v, "true")
}

func getCachedOrFreshKernel(ctx context.Context, maxAge time.Duration) KernelReport {
	kernelMu.RLock()
	cached := lastKernel
	kernelMu.RUnlock()
	if cached.CheckedAt != "" {
		if parsed, err := time.Parse("2006-01-02 15:04:05", cached.CheckedAt); err == nil && time.Since(parsed) <= maxAge {
			return cached
		}
	}
	return evaluateKernelsAndDKMS(ctx, autoHoldEnabled())
}

func aptPolicyDetails(ctx context.Context, pkgs []string) (map[string]string, map[string]string) {
	origins := map[string]string{}
	versions := map[string]string{}
	if len(pkgs) == 0 || !hasCmd("apt-cache") {
		return origins, versions
	}
	args := append([]string{"policy"}, pkgs...)
	out, err := runShort(ctx, 20*time.Second, "apt-cache", args...)
	if err != nil && strings.TrimSpace(out) == "" {
		return origins, versions
	}
	var curPkg string
	inCandidateTable := false
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") && strings.HasSuffix(line, ":") {
			curPkg = strings.TrimSuffix(strings.TrimSpace(line), ":")
			inCandidateTable = false
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Candidate:") && curPkg != "" {
			cand := strings.TrimSpace(strings.TrimPrefix(trimmed, "Candidate:"))
			if cand != "" && cand != "(none)" {
				versions[curPkg] = cand
			}
			continue
		}
		if strings.HasPrefix(trimmed, "Version table:") {
			inCandidateTable = true
			continue
		}
		if inCandidateTable && curPkg != "" {
			if strings.HasPrefix(trimmed, "500 ") || strings.HasPrefix(trimmed, "100 ") || strings.HasPrefix(trimmed, "990 ") {
				fields := strings.Fields(trimmed)
				if len(fields) >= 2 {
					repoURL := fields[1]
					if strings.HasPrefix(repoURL, "http") &&
						!strings.Contains(repoURL, "deb.debian.org") &&
						!strings.Contains(repoURL, "security.debian.org") &&
						!strings.Contains(repoURL, "ftp.debian.org") {
						if u, err := url.Parse(repoURL); err == nil && u.Host != "" {
							if _, exists := origins[curPkg]; !exists {
								origins[curPkg] = u.Host
							}
						}
					}
				}
			}
		}
	}
	return origins, versions
}

func fetchAptUpdates(ctx context.Context, refreshCache bool) ([]PackageItem, []PackageItem, string) {
	if !hasCmd("apt") {
		return nil, nil, "apt not found"
	}
	if refreshCache {
		if bin, args, err := wrapPrivilegedCmd("apt-get", "update"); err == nil {
			if out, uerr := runShort(ctx, 40*time.Second, bin, args...); uerr != nil {
				return nil, nil, "apt-get update: " + firstLine(strings.TrimSpace(out)+uerr.Error())
			}
		}
	}
	out, err := runShort(ctx, 30*time.Second, "apt", "list", "--upgradable")
	if err != nil && strings.TrimSpace(out) == "" {
		return nil, nil, "apt list --upgradable: " + firstLine(err.Error())
	}

	var rawItems []PackageItem
	var names []string
	re := regexp.MustCompile(`^([^/\s]+)/(\S+)\s+(\S+)\s+\S+\s+\[upgradable from:\s+([^\]]+)\]`)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		m := re.FindStringSubmatch(line)
		if len(m) == 5 {
			if m[1] == kernelMetaI || m[1] == kernelMetaH {
				continue
			}
			rawItems = append(rawItems, PackageItem{
				Name:       m[1],
				Origin:     m[2],
				NewVersion: m[3],
				Version:    m[4],
				Source:     "apt",
				Installed:  true,
			})
			names = append(names, m[1])
		}
	}

	customMap, _ := aptPolicyDetails(ctx, names)
	titleMap := loadAppTitleMap(ctx)
	var official, custom []PackageItem
	for _, it := range rawItems {
		it.Title = titleMap[it.Name]
		if host, isCustom := customMap[it.Name]; isCustom {
			it.Source = "custom-repo"
			it.Origin = host
			custom = append(custom, it)
		} else {
			official = append(official, it)
		}
	}
	return official, custom, ""
}

func fetchFlatpakUpdates(ctx context.Context) ([]PackageItem, bool, bool, string) {
	if !hasCmd("flatpak") {
		return nil, false, false, ""
	}
	flathubOK := isFlathubEnabled(ctx)
	if !flathubOK {
		return nil, true, false, ""
	}

	items := []PackageItem{}
	seen := map[string]bool{}
	out, err := runShort(ctx, 40*time.Second, "flatpak", "remote-ls", "--updates", "--columns=application,name,version,origin")
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return nil, true, true, "flatpak updates: " + firstLine(msg)
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		appID := strings.TrimSpace(cols[0])
		if appID == "" {
			continue
		}
		title := ""
		if len(cols) > 1 {
			title = strings.TrimSpace(cols[1])
		}
		ver := ""
		if len(cols) > 2 {
			ver = strings.TrimSpace(cols[2])
		}
		origin := "flathub"
		if len(cols) > 3 && strings.TrimSpace(cols[3]) != "" {
			origin = strings.TrimSpace(cols[3])
		}
		seen[appID] = true
		items = append(items, PackageItem{
			Name:       appID,
			Title:      title,
			NewVersion: ver,
			Source:     "flatpak",
			Origin:     origin,
			Installed:  true,
		})
	}

	if extOut, extErr := runShort(ctx, 20*time.Second, "flatpak", "list", "--runtime", "--columns=application,branch,origin"); extErr == nil {
		for _, line := range strings.Split(extOut, "\n") {
			cols := strings.Split(strings.TrimSpace(line), "\t")
			if len(cols) < 1 || cols[0] == "" {
				continue
			}
			appID := strings.TrimSpace(cols[0])
			if !strings.Contains(appID, "codecs-extra") || seen[appID] {
				continue
			}
			branch := ""
			if len(cols) > 1 {
				branch = strings.TrimSpace(cols[1])
			}
			origin := "flathub"
			if len(cols) > 2 && strings.TrimSpace(cols[2]) != "" {
				origin = strings.TrimSpace(cols[2])
			}
			seen[appID] = true
			items = append(items, PackageItem{
				Name:       appID,
				NewVersion: branch,
				Source:     "flatpak",
				Origin:     origin,
				Installed:  true,
			})
		}
	}

	return items, true, true, ""
}

func fetchSnapUpdates(ctx context.Context) ([]PackageItem, bool, string) {
	if !hasCmd("snap") {
		return nil, false, ""
	}
	out, err := runShort(ctx, 30*time.Second, "snap", "refresh", "--list")
	if err != nil {
		low := strings.ToLower(out + err.Error())
		if strings.Contains(low, "all snaps up to date") {
			return nil, true, ""
		}
		return nil, true, "snap refresh --list: " + firstLine(strings.TrimSpace(out)+err.Error())
	}
	titleMap := loadAppTitleMap(ctx)
	var items []PackageItem
	for i, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 || line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			items = append(items, PackageItem{
				Name:       fields[0],
				Title:      titleMap["snap:"+fields[0]],
				NewVersion: fields[1],
				Source:     "snap",
				Origin:     "snapcraft",
				Installed:  true,
			})
		}
	}
	return items, true, ""
}

func installedLookup(ctx context.Context) map[string]bool {
	inst := map[string]bool{}
	if out, err := runShort(ctx, 15*time.Second, "dpkg-query", "-W", "-f=${Package}\t${Status}\n"); err == nil {
		for _, l := range strings.Split(out, "\n") {
			cols := strings.Split(l, "\t")
			if len(cols) == 2 && strings.Contains(cols[1], "install ok installed") {
				inst["apt:"+cols[0]] = true
			}
		}
	}
	if hasCmd("flatpak") {
		if out, err := runShort(ctx, 15*time.Second, "flatpak", "list", "--app", "--columns=application"); err == nil {
			for _, l := range strings.Split(out, "\n") {
				if id := strings.TrimSpace(l); id != "" {
					inst["flatpak:"+id] = true
				}
			}
		}
	}
	if hasCmd("snap") {
		if out, err := runShort(ctx, 15*time.Second, "snap", "list"); err == nil {
			for i, l := range strings.Split(out, "\n") {
				if i > 0 {
					if f := strings.Fields(l); len(f) > 0 {
						inst["snap:"+f[0]] = true
					}
				}
			}
		}
	}
	return inst
}

func isSettingsLikeName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, suf := range []string{" settings", " preferences", " configuration"} {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	for _, exact := range []string{"bulk rename", "log out", "run program...", "removable drives and media"} {
		if low == exact {
			return true
		}
	}
	return false
}

func isUserDesktopEntry(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	inDesktopEntry := false
	isApp := false
	hasName := false
	hasExec := false
	nameVal := ""
	currentDE := strings.ToLower(strings.TrimSpace(os.Getenv("XDG_CURRENT_DESKTOP")))

	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inDesktopEntry = (line == "[Desktop Entry]")
			continue
		}
		if !inDesktopEntry {
			continue
		}
		low := strings.ToLower(line)
		switch {
		case low == "type=application":
			isApp = true
		case strings.HasPrefix(line, "Name="):
			nameVal = strings.TrimSpace(strings.TrimPrefix(line, "Name="))
			hasName = nameVal != ""
		case strings.HasPrefix(line, "Exec="):
			hasExec = strings.TrimSpace(strings.TrimPrefix(line, "Exec=")) != ""
		case low == "nodisplay=true" || low == "hidden=true" || low == "terminal=true":
			return false
		case strings.HasPrefix(line, "OnlyShowIn="):
			if currentDE != "" {
				allowed := strings.ToLower(strings.TrimPrefix(line, "OnlyShowIn="))
				matched := false
				for _, tok := range strings.Split(allowed, ";") {
					t := strings.TrimSpace(tok)
					if t != "" && strings.Contains(currentDE, t) {
						matched = true
						break
					}
				}
				if !matched {
					return false
				}
			}
		case strings.HasPrefix(line, "Categories="):
			cats := ";" + strings.ToLower(strings.TrimPrefix(line, "Categories=")) + ";"
			for _, skip := range []string{";desktopsettings;", ";hardwaresettings;", ";screensaver;", ";x-xfce-settingsdialog;"} {
				if strings.Contains(cats, skip) {
					return false
				}
			}
			if strings.Contains(cats, ";settings;") {
				keep := false
				for _, allow := range []string{";packagemanager;", ";filesystem;", ";monitor;", ";security;", ";network;", ";audiovideo;", ";graphics;", ";office;", ";development;", ";game;", ";education;", ";science;"} {
					if strings.Contains(cats, allow) {
						keep = true
						break
					}
				}
				if !keep {
					return false
				}
			}
		}
	}
	if !isApp || !hasName || !hasExec {
		return false
	}
	if isSettingsLikeName(nameVal) {
		return false
	}
	return true
}

func isLibraryOrSupportPkg(pkg string) bool {
	p := strings.ToLower(strings.TrimSpace(pkg))
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "lib") {
		return true
	}
	for _, suf := range []string{"-common", "-data", "-doc", "-dev", "-dbg", "-l10n", "-i18n", "-bin", "-utils"} {
		if strings.HasSuffix(p, suf) {
			return true
		}
	}
	return false
}

func isProtectedAptPkg(pkg, ess, prio string) bool {
	p := strings.ToLower(strings.TrimSpace(pkg))
	if strings.EqualFold(ess, "yes") || prio == "required" || prio == "important" {
		return true
	}
	if isLibraryOrSupportPkg(p) {
		return true
	}
	for _, pre := range []string{
		"linux-image-", "linux-headers-", "linux-kbuild-",
		"firmware-", "nvidia-", "broadcom-sta", "xserver-xorg-video-",
		"systemd", "dbus", "gvfs", "polkit", "policykit", "network-manager",
		"xfce4-session", "xfce4-panel", "xfce4-settings", "xfwm4", "xfdesktop4",
		"gnome-shell", "gnome-session", "gnome-control-center", "mutter",
		"plasma-desktop", "plasma-workspace", "kwin-", "systemsettings",
		"cinnamon", "nemo", "muffin",
		"mate-desktop", "mate-session-manager", "mate-panel", "marco",
	} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	switch p {
	case "apt", "dpkg", "base-files", "base-passwd", "dkms", "dah", "wl", "udev",
		"intel-microcode", "amd64-microcode", "lightdm", "gdm3", "sddm", "xterm",
		"gnome-terminal", "konsole", "mate-terminal", "xfce4-terminal":
		return true
	}
	return false
}

func detectDesktopAppPackages(ctx context.Context) (map[string]bool, map[string]string) {
	pkgs := map[string]bool{}
	bestTitle := map[string]string{}
	var desktopFiles []string
	fileNameMap := map[string]string{}
	fileTitleMap := map[string]string{}

	for _, dir := range []string{"/usr/share/applications", "/usr/local/share/applications"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".desktop") {
				full := filepath.Join(dir, e.Name())
				if isUserDesktopEntry(full) {
					desktopFiles = append(desktopFiles, full)
					fileNameMap[full] = strings.TrimSuffix(e.Name(), ".desktop")
					fileTitleMap[full] = parseDesktopName(full)
				}
			}
		}
	}
	if len(desktopFiles) == 0 || !hasCmd("dpkg-query") {
		return pkgs, bestTitle
	}
	var combinedOut strings.Builder
	for i := 0; i < len(desktopFiles); i += 40 {
		end := i + 40
		if end > len(desktopFiles) {
			end = len(desktopFiles)
		}
		args := append([]string{"-S"}, desktopFiles[i:end]...)
		if chunkOut, err := runShort(ctx, 10*time.Second, "dpkg-query", args...); err == nil {
			combinedOut.WriteString(chunkOut)
			combinedOut.WriteByte('\n')
		}
	}
	if out := combinedOut.String(); out != "" {
		for _, line := range strings.Split(out, "\n") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) != 2 {
				continue
			}
			file := strings.TrimSpace(parts[1])
			stem := fileNameMap[file]
			title := fileTitleMap[file]
			for _, p := range strings.Split(parts[0], ",") {
				clean := strings.TrimSpace(p)
				if clean == "" || isLibraryOrSupportPkg(clean) {
					continue
				}
				pkgs[clean] = true
				if title != "" {
					if bestTitle[clean] == "" || strings.EqualFold(stem, clean) {
						bestTitle[clean] = title
					}
				}
			}
		}
	}
	for _, lo := range []struct {
		pkg   string
		file  string
		title string
	}{
		{"libreoffice-writer", "/usr/share/applications/libreoffice-writer.desktop", "LibreOffice Writer"},
		{"libreoffice-calc", "/usr/share/applications/libreoffice-calc.desktop", "LibreOffice Calc"},
		{"libreoffice-impress", "/usr/share/applications/libreoffice-impress.desktop", "LibreOffice Impress"},
		{"libreoffice-draw", "/usr/share/applications/libreoffice-draw.desktop", "LibreOffice Draw"},
		{"libreoffice-math", "/usr/share/applications/libreoffice-math.desktop", "LibreOffice Math"},
		{"libreoffice-base", "/usr/share/applications/libreoffice-base.desktop", "LibreOffice Base"},
	} {
		if _, err := os.Stat(lo.file); err == nil {
			pkgs[lo.pkg] = true
			if bestTitle[lo.pkg] == "" {
				bestTitle[lo.pkg] = lo.title
			}
		}
	}
	return pkgs, bestTitle
}

func fetchInstalled(ctx context.Context) ([]PackageItem, []string) {
	var list []PackageItem
	var errs []string
	titleMap := loadAppTitleMap(ctx)
	desktopPkgs, desktopTitles := detectDesktopAppPackages(ctx)

	if hasCmd("apt-mark") && hasCmd("dpkg-query") {
		manualOut, _ := runShort(ctx, 15*time.Second, "apt-mark", "showmanual")
		manualSet := map[string]bool{}
		for _, l := range strings.Split(manualOut, "\n") {
			if p := strings.TrimSpace(l); p != "" {
				manualSet[p] = true
			}
		}
		out, err := runShort(ctx, 20*time.Second, "dpkg-query", "-W", "-f=${Package}\t${Version}\t${Essential}\t${Priority}\t${binary:Summary}\n")
		if err != nil && len(out) == 0 {
			errs = append(errs, "dpkg-query: "+err.Error())
		} else {
			var manualNames []string
			var aptRows []PackageItem
			for _, line := range strings.Split(out, "\n") {
				cols := strings.Split(line, "\t")
				if len(cols) < 2 {
					continue
				}
				pkgName := strings.TrimSpace(cols[0])
				if pkgName == "" || (!manualSet[pkgName] && !desktopPkgs[pkgName]) {
					continue
				}
				ess := ""
				if len(cols) > 2 {
					ess = strings.TrimSpace(cols[2])
				}
				prio := ""
				if len(cols) > 3 {
					prio = strings.TrimSpace(cols[3])
				}
				desc := ""
				if len(cols) > 4 {
					desc = strings.TrimSpace(cols[4])
				}
				aptRows = append(aptRows, PackageItem{
					Name:        pkgName,
					Version:     strings.TrimSpace(cols[1]),
					Source:      "apt",
					Description: desc,
					Installed:   true,
					Protected:   isProtectedAptPkg(pkgName, ess, prio),
					DesktopApp:  desktopPkgs[pkgName],
				})
				manualNames = append(manualNames, pkgName)
			}
			customMap, _ := aptPolicyDetails(ctx, manualNames)
			for _, it := range aptRows {
				if dt := desktopTitles[it.Name]; dt != "" {
					it.Title = dt
				} else if tm := titleMap[it.Name]; tm != "" {
					it.Title = tm
				}
				if host, ok := customMap[it.Name]; ok {
					it.Source = "custom-repo"
					it.Origin = host
				}
				list = append(list, it)
			}
		}
	}

	if hasCmd("flatpak") {
		out, err := runShort(ctx, 20*time.Second, "flatpak", "list", "--app", "--columns=application,name,version,origin")
		if err != nil && strings.TrimSpace(out) == "" {
			errs = append(errs, "flatpak list: "+firstLine(strings.TrimSpace(out)+err.Error()))
		} else {
			for _, line := range strings.Split(out, "\n") {
				cols := strings.Split(strings.TrimSpace(line), "\t")
				if len(cols) == 0 || strings.TrimSpace(cols[0]) == "" {
					continue
				}
				title, ver, origin := "", "", ""
				if len(cols) > 1 {
					title = strings.TrimSpace(cols[1])
				}
				if len(cols) > 2 {
					ver = strings.TrimSpace(cols[2])
				}
				if len(cols) > 3 {
					origin = strings.TrimSpace(cols[3])
				}
				list = append(list, PackageItem{
					Name:        strings.TrimSpace(cols[0]),
					Title:       title,
					Version:     ver,
					Source:      "flatpak",
					Origin:      origin,
					Description: title,
					Installed:   true,
					DesktopApp:  true,
				})
			}
		}
	}

	if hasCmd("snap") {
		out, err := runShort(ctx, 20*time.Second, "snap", "list")
		if err == nil {
			for i, line := range strings.Split(out, "\n") {
				if i == 0 || strings.TrimSpace(line) == "" {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					list = append(list, PackageItem{
						Name:        fields[0],
						Title:       titleMap["snap:"+fields[0]],
						Version:     fields[1],
						Source:      "snap",
						Origin:      "snapcraft",
						Description: "Snap package",
						Installed:   true,
						Protected:   fields[0] == "core" || fields[0] == "snapd",
						DesktopApp:  fields[0] != "core" && fields[0] != "snapd",
					})
				}
			}
		}
	}

	list = append(list, fetchAppImages(ctx, false)...)

	sort.Slice(list, func(i, j int) bool {
		ki := strings.ToLower(list[i].Title)
		if ki == "" {
			ki = strings.ToLower(list[i].Name)
		}
		kj := strings.ToLower(list[j].Title)
		if kj == "" {
			kj = strings.ToLower(list[j].Name)
		}
		if ki != kj {
			return ki < kj
		}
		return list[i].Source < list[j].Source
	})
	return list, errs
}

type FeaturedSection struct {
	ID       string        `json:"id"`
	Title    string        `json:"title"`
	Subtitle string        `json:"subtitle"`
	Items    []PackageItem `json:"items"`
}

type FeaturedResponse struct {
	Sections []FeaturedSection `json:"sections"`
}

type featuredCacheEntry struct {
	items     []PackageItem
	fetchedAt time.Time
}

var (
	featuredCacheMu sync.RWMutex
	featuredFeeds   = map[string]featuredCacheEntry{}
)

func fetchFlathubCollection(ctx context.Context, collection string, limit int, forceRefresh bool) []PackageItem {
	featuredCacheMu.RLock()
	if !forceRefresh {
		if ent, ok := featuredFeeds[collection]; ok && len(ent.items) > 0 && time.Since(ent.fetchedAt) < 30*time.Minute {
			cached := make([]PackageItem, len(ent.items))
			copy(cached, ent.items)
			featuredCacheMu.RUnlock()
			return cached
		}
	}
	featuredCacheMu.RUnlock()

	apiURL := fmt.Sprintf("https://flathub.org/api/v2/collection/%s?page=1&per_page=%d", collection, limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", "DAH-DebianAppHub/0.1")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var parsed struct {
		Hits []struct {
			AppID                string `json:"app_id"`
			Name                 string `json:"name"`
			Summary              string `json:"summary"`
			VerificationVerified bool   `json:"verification_verified"`
			VerificationWebsite  string `json:"verification_website"`
			VerificationLogin    string `json:"verification_login_name"`
			VerificationProvider string `json:"verification_login_provider"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&parsed); err != nil {
		return nil
	}

	var out []PackageItem
	for _, h := range parsed.Hits {
		if h.AppID == "" {
			continue
		}
		vBy := ""
		if h.VerificationVerified {
			switch {
			case h.VerificationWebsite != "":
				vBy = "Verified by website (" + h.VerificationWebsite + ")"
			case h.VerificationLogin != "" && h.VerificationProvider != "":
				vBy = "Verified via " + h.VerificationProvider + " (" + h.VerificationLogin + ")"
			case h.VerificationLogin != "":
				vBy = "Verified publisher (" + h.VerificationLogin + ")"
			default:
				vBy = "Verified on Flathub"
			}
		}
		out = append(out, PackageItem{
			Name:        h.AppID,
			Title:       h.Name,
			Source:      "flatpak",
			Origin:      "flathub",
			Description: h.Summary,
			Verified:    h.VerificationVerified,
			VerifiedBy:  vBy,
		})
	}
	if len(out) > 0 {
		featuredCacheMu.Lock()
		featuredFeeds[collection] = featuredCacheEntry{items: out, fetchedAt: time.Now()}
		featuredCacheMu.Unlock()
	}
	return out
}

func fetchLiveSnapFeatured(ctx context.Context, instSet map[string]bool) []PackageItem {
	if !hasCmd("snap") {
		return nil
	}
	out, err := runShort(ctx, 10*time.Second, "snap", "find", "--section=featured")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	var outList []PackageItem
	for i, line := range strings.Split(out, "\n") {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		name := fields[0]
		if instSet["snap:"+name] {
			continue
		}
		pub := fields[2]
		isVer := false
		vBy := ""
		if strings.HasSuffix(pub, "✓") || strings.HasSuffix(pub, "**") {
			isVer = true
			cleanPub := strings.TrimRight(pub, "✓*")
			vBy = "Verified publisher (" + cleanPub + ")"
		}
		descParts := fields[4:]
		if len(descParts) > 1 && (descParts[0] == "-" || descParts[0] == "classic" || descParts[0] == "devmode") {
			descParts = descParts[1:]
		}
		outList = append(outList, PackageItem{
			Name:        name,
			Version:     fields[1],
			Source:      "snap",
			Origin:      "snapcraft",
			Description: strings.Join(descParts, " "),
			Verified:    isVer,
			VerifiedBy:  vBy,
		})
		if len(outList) >= 10 {
			break
		}
	}
	return outList
}

func buildFeaturedStore(ctx context.Context, forceRefresh bool) FeaturedResponse {
	instSet := installedLookup(ctx)
	hasFlatpak := hasCmd("flatpak")

	var sections []FeaturedSection
	seenIDs := map[string]bool{}

	if hasFlatpak {
		trendingRaw := fetchFlathubCollection(ctx, "trending", 24, forceRefresh)
		var trending []PackageItem
		for _, it := range trendingRaw {
			if instSet["flatpak:"+it.Name] || seenIDs[it.Name] {
				continue
			}
			seenIDs[it.Name] = true
			trending = append(trending, it)
			if len(trending) >= 24 {
				break
			}
		}
		if len(trending) > 0 {
			sections = append(sections, FeaturedSection{
				ID:       "flathub-trending",
				Title:    "Trending on Flathub",
				Subtitle: "Live upstream trending feed · already-installed apps hidden",
				Items:    trending,
			})
		}

		recentRaw := fetchFlathubCollection(ctx, "recently-updated", 24, forceRefresh)
		var recent []PackageItem
		for _, it := range recentRaw {
			if instSet["flatpak:"+it.Name] || seenIDs[it.Name] {
				continue
			}
			seenIDs[it.Name] = true
			recent = append(recent, it)
			if len(recent) >= 24 {
				break
			}
		}
		if len(recent) > 0 {
			sections = append(sections, FeaturedSection{
				ID:       "flathub-updated",
				Title:    "Recently Updated on Flathub",
				Subtitle: "Live upstream release feed · already-installed apps hidden",
				Items:    recent,
			})
		}
	}

	if snapItems := fetchLiveSnapFeatured(ctx, instSet); len(snapItems) > 0 {
		sections = append(sections, FeaturedSection{
			ID:       "snap-featured",
			Title:    "Featured on Snapcraft",
			Subtitle: "Live snap find --section=featured · uninstalled only",
			Items:    snapItems,
		})
	}

	if len(sections) == 0 {
		popular := []string{
			"firefox-esr", "vlc", "gimp", "inkscape", "libreoffice",
			"thunderbird", "obs-studio", "audacity", "bleachbit", "htop",
			"timeshift", "gparted", "synaptic", "filezilla", "transmission-gtk",
			"qbittorrent", "okular", "evince", "krita", "blender",
			"kdenlive", "shotwell", "rhythmbox", "geany",
		}
		var aptItems []PackageItem
		for _, pkg := range popular {
			if instSet["apt:"+pkg] || seenIDs[pkg] {
				continue
			}
			found, _ := searchPackages(ctx, pkg, "apt")
			for _, it := range found {
				if it.Name == pkg && !instSet["apt:"+it.Name] && !seenIDs[it.Name] {
					seenIDs[it.Name] = true
					aptItems = append(aptItems, it)
					break
				}
			}
			if len(aptItems) >= 12 {
				break
			}
		}
		if len(aptItems) > 0 {
			sections = append(sections, FeaturedSection{
				ID:       "apt-popular",
				Title:    "Popular Debian Apps",
				Subtitle: "Curated from your APT repositories · already-installed apps hidden",
				Items:    aptItems,
			})
		}
	}

	return FeaturedResponse{Sections: sections}
}

func expandSearchTerms(query string) []string {
	qLow := strings.ToLower(strings.TrimSpace(query))
	synonyms := map[string][]string{
		"browser":   {"browser", "web browser"},
		"browsers":  {"browser", "web browser"},
		"email":     {"email", "mail client"},
		"mail":      {"email", "mail client"},
		"office":    {"office", "spreadsheet", "word processor"},
		"chat":      {"chat", "messenger", "messaging"},
		"messaging": {"chat", "messenger", "messaging"},
		"music":     {"music", "audio player"},
		"audio":     {"music", "audio player"},
		"video":     {"video", "media player"},
		"media":     {"video", "media player"},
		"photo":     {"photo", "image editor"},
		"image":     {"photo", "image editor"},
		"pdf":       {"pdf", "document viewer"},
		"notes":     {"notes", "markdown"},
		"code":      {"code editor", "ide"},
		"torrent":   {"torrent", "bittorrent"},
		"vpn":       {"vpn", "wireguard"},
	}
	if list, ok := synonyms[qLow]; ok {
		return list
	}
	return []string{query}
}

func searchPackages(ctx context.Context, query, source string) ([]PackageItem, []string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	terms := expandSearchTerms(query)
	var results []PackageItem
	var errs []string
	instSet := installedLookup(ctx)
	titleMap := loadAppTitleMap(ctx)

	if (source == "" || source == "all" || source == "apt" || source == "custom-repo") && hasCmd("apt-cache") {
		var aptOutBuf strings.Builder
		var err error
		for _, term := range terms {
			o, e := runShort(ctx, 25*time.Second, "apt-cache", "search", term)
			if e != nil && len(o) == 0 {
				err = e
				continue
			}
			aptOutBuf.WriteString(o)
			aptOutBuf.WriteString("\n")
		}
		out := aptOutBuf.String()
		if err != nil && len(out) == 0 {
			errs = append(errs, "apt-cache search: "+err.Error())
		} else {
			var aptItems []PackageItem
			var names []string
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				parts := strings.SplitN(line, " - ", 2)
				name := strings.TrimSpace(parts[0])
				desc := ""
				if len(parts) > 1 {
					desc = strings.TrimSpace(parts[1])
				}
				if name == "" {
					continue
				}
				aptItems = append(aptItems, PackageItem{
					Name:        name,
					Source:      "apt",
					Description: desc,
					Installed:   instSet["apt:"+name],
				})
				names = append(names, name)
				if len(aptItems) >= 150 {
					break
				}
			}
			customMap, verMap := aptPolicyDetails(ctx, names)
			for _, it := range aptItems {
				it.Title = titleMap[it.Name]
				it.Version = verMap[it.Name]
				if host, ok := customMap[it.Name]; ok {
					it.Source = "custom-repo"
					it.Origin = host
				}
				if source == "custom-repo" && it.Source != "custom-repo" {
					continue
				}
				if source == "apt" && it.Source != "apt" {
					continue
				}
				results = append(results, it)
			}
		}
	}

	if (source == "" || source == "all" || source == "flatpak") && hasCmd("flatpak") {
		var verifiedMap map[string]string
		var verWG sync.WaitGroup
		verWG.Add(1)
		go func() {
			defer verWG.Done()
			verifiedMap = fetchFlathubVerified(ctx, query)
		}()

		var fpOutBuf strings.Builder
		var err error
		for _, term := range terms {
			o, e := runShort(ctx, 25*time.Second, "flatpak", "search", "--columns=application,name,version,remotes,description", term)
			if e != nil && len(o) == 0 {
				err = e
				continue
			}
			fpOutBuf.WriteString(o)
			fpOutBuf.WriteString("\n")
		}
		out := fpOutBuf.String()
		verWG.Wait()
		if err != nil && len(out) == 0 {
			errs = append(errs, "flatpak search: "+err.Error())
		} else {
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(strings.ToLower(line), "no matches") {
					continue
				}
				cols := strings.Split(line, "\t")
				appID := strings.TrimSpace(cols[0])
				if appID == "" || strings.EqualFold(appID, "application") {
					continue
				}
				title, ver, remote, desc := "", "", "", ""
				if len(cols) > 1 {
					title = strings.TrimSpace(cols[1])
				}
				if len(cols) > 2 {
					ver = strings.TrimSpace(cols[2])
				}
				if len(cols) > 3 {
					remote = strings.TrimSpace(cols[3])
				}
				if len(cols) > 4 {
					desc = strings.TrimSpace(cols[4])
				}
				vBy, isVer := verifiedMap[appID]
				results = append(results, PackageItem{
					Name:        appID,
					Title:       title,
					Version:     ver,
					Source:      "flatpak",
					Origin:      remote,
					Description: desc,
					Installed:   instSet["flatpak:"+appID],
					Verified:    isVer,
					VerifiedBy:  vBy,
				})
			}
		}
	}

	if (source == "" || source == "all" || source == "snap") && hasCmd("snap") {
		out, err := runShort(ctx, 25*time.Second, "snap", "find", query)
		if err == nil {
			for i, line := range strings.Split(out, "\n") {
				if i == 0 || strings.TrimSpace(line) == "" {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) >= 5 {
					pub := fields[2]
					isVer := false
					vBy := ""
					if strings.HasSuffix(pub, "✓") || strings.HasSuffix(pub, "**") {
						isVer = true
						cleanPub := strings.TrimSuffix(strings.TrimSuffix(pub, "✓"), "**")
						vBy = fmt.Sprintf("Verified publisher on Snapcraft (%s)", cleanPub)
					}
					results = append(results, PackageItem{
						Name:        fields[0],
						Title:       titleMap["snap:"+fields[0]],
						Version:     fields[1],
						Source:      "snap",
						Origin:      "snapcraft",
						Description: strings.Join(fields[4:], " "),
						Installed:   instSet["snap:"+fields[0]],
						Verified:    isVer,
						VerifiedBy:  vBy,
					})
				}
			}
		}
	}

	if source == "" || source == "all" || source == "appimage" {
		qLow := strings.ToLower(query)
		for _, ai := range fetchAppImages(ctx, false) {
			if strings.Contains(strings.ToLower(ai.Name), qLow) || strings.Contains(strings.ToLower(ai.Title), qLow) {
				results = append(results, ai)
			}
		}
	}

	seenRes := map[string]bool{}
	deduped := make([]PackageItem, 0, len(results))
	for _, it := range results {
		key := strings.ToLower(it.Source + ":" + it.Name)
		if seenRes[key] {
			continue
		}
		seenRes[key] = true
		deduped = append(deduped, it)
	}
	results = deduped

	qLow := strings.ToLower(query)
	var filtered []PackageItem
	for _, it := range results {
		if strings.Contains(strings.ToLower(it.Name), qLow) ||
			strings.Contains(strings.ToLower(it.Title), qLow) ||
			strings.Contains(strings.ToLower(it.Description), qLow) {
			filtered = append(filtered, it)
		}
	}
	results = filtered

	rankScore := func(it PackageItem) int {
		name := strings.ToLower(it.Name)
		title := strings.ToLower(it.Title)
		desc := strings.ToLower(it.Description)
		score := 0
		switch {
		case name == qLow || title == qLow:
			score = 100
		case strings.HasPrefix(name, qLow) || strings.HasPrefix(title, qLow):
			score = 80
		case strings.Contains(name, qLow) || strings.Contains(title, qLow):
			score = 50
		case strings.Contains(desc, qLow):
			score = 20
		}
		if it.Verified {
			score += 5
		}
		if it.Installed {
			score += 2
		}
		return score
	}
	sort.SliceStable(results, func(i, j int) bool {
		si, sj := rankScore(results[i]), rankScore(results[j])
		if si != sj {
			return si > sj
		}
		li := strings.ToLower(results[i].Title)
		if li == "" {
			li = strings.ToLower(results[i].Name)
		}
		lj := strings.ToLower(results[j].Title)
		if lj == "" {
			lj = strings.ToLower(results[j].Name)
		}
		return li < lj
	})

	return results, errs
}

func fetchFlathubVerified(ctx context.Context, query string) map[string]string {
	out := make(map[string]string)
	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	payload, err := json.Marshal(map[string]any{
		"query":   query,
		"filters": []any{},
	})
	if err != nil {
		return out
	}
	req, err := http.NewRequestWithContext(tCtx, http.MethodPost, "https://flathub.org/api/v2/search", bytes.NewReader(payload))
	if err != nil {
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "dah/0.1")

	resp, err := httpClient.Do(req)
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out
	}

	var parsed struct {
		Hits []struct {
			AppID                 string `json:"app_id"`
			VerificationVerified  bool   `json:"verification_verified"`
			VerificationWebsite   string `json:"verification_website"`
			VerificationLoginName string `json:"verification_login_name"`
			VerificationProvider  string `json:"verification_login_provider"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&parsed); err != nil {
		return out
	}
	for _, h := range parsed.Hits {
		if !h.VerificationVerified || h.AppID == "" {
			continue
		}
		label := "Verified on Flathub"
		if h.VerificationWebsite != "" {
			label = fmt.Sprintf("Verified on Flathub (%s)", h.VerificationWebsite)
		} else if h.VerificationLoginName != "" {
			if h.VerificationProvider != "" {
				label = fmt.Sprintf("Verified on Flathub (@%s via %s)", h.VerificationLoginName, h.VerificationProvider)
			} else {
				label = fmt.Sprintf("Verified on Flathub (@%s)", h.VerificationLoginName)
			}
		}
		out[h.AppID] = label
	}
	return out
}

type RemovePreviewResponse struct {
	Target      string   `json:"target"`
	Source      string   `json:"source"`
	AlsoRemoved []string `json:"alsoRemoved,omitempty"`
	AutoRemoved []string `json:"autoRemoved,omitempty"`
	Notes       []string `json:"notes,omitempty"`
}

func parseAptPkgListBlock(lines []string, startIdx int) []string {
	var out []string
	for i := startIdx; i < len(lines); i++ {
		line := lines[i]
		if !strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "\t") {
			break
		}
		for _, tok := range strings.Fields(line) {
			clean := strings.TrimSuffix(tok, "*")
			if clean != "" {
				out = append(out, clean)
			}
		}
	}
	return out
}

func previewPackageRemoval(ctx context.Context, source, target string) (RemovePreviewResponse, error) {
	rep := RemovePreviewResponse{
		Target: strings.TrimSpace(target),
		Source: strings.TrimSpace(source),
	}
	switch rep.Source {
	case "apt", "custom-repo":
		if err := validatePkgTarget(rep.Target); err != nil {
			return rep, err
		}
		if !hasCmd("apt-get") {
			return rep, errors.New("apt-get not found")
		}
		out, err := runShort(ctx, 15*time.Second, "apt-get", "-s", "remove", rep.Target)
		if err != nil && strings.TrimSpace(out) == "" {
			return rep, errors.New("apt simulation failed: " + firstLine(err.Error()))
		}
		lines := strings.Split(out, "\n")
		for i, raw := range lines {
			trimmed := strings.TrimSpace(raw)
			if strings.HasPrefix(trimmed, "The following packages will be REMOVED:") {
				for _, p := range parseAptPkgListBlock(lines, i+1) {
					if p != rep.Target {
						rep.AlsoRemoved = append(rep.AlsoRemoved, p)
					}
				}
			} else if strings.HasPrefix(trimmed, "The following packages were automatically installed and are no longer required:") {
				rep.AutoRemoved = parseAptPkgListBlock(lines, i+1)
			}
		}
		if len(rep.AlsoRemoved) == 0 && len(rep.AutoRemoved) == 0 {
			rep.Notes = append(rep.Notes, "Standalone package — no other packages will be removed or marked for autoremove.")
		}
	case "flatpak":
		if err := validatePkgTarget(rep.Target); err != nil {
			return rep, err
		}
		rep.Notes = append(rep.Notes, "Removes the Flatpak application only. Any shared runtimes left unused can be cleared later with Clean Unused.")
	case "snap":
		if err := validatePkgTarget(rep.Target); err != nil {
			return rep, err
		}
		rep.Notes = append(rep.Notes, "Removes the Snap package and creates a standard Snap data snapshot.")
	case "appimage":
		if _, _, err := safeAppImageBase(rep.Target); err != nil {
			return rep, err
		}
		rep.Notes = append(rep.Notes, "Deletes the portable .AppImage binary, cached icon, and desktop menu shortcut.")
	default:
		return rep, errors.New("unknown package source")
	}
	return rep, nil
}

// buildPruneOldKernelsScript uses a for-loop (not a piped subshell) so pruned counters survive.
func buildPruneOldKernelsScript(keep int) string {
	if keep < 2 {
		keep = 2
	}
	return fmt.Sprintf(`held_pkgs=$(apt-mark showhold 2>/dev/null || true)
imgs=$(dpkg-query -W -f='${Package}\t${Status}\n' 'linux-image-*' 2>/dev/null \
  | awk -F'\t' '$2 ~ /install ok installed/ && $1 !~ /^linux-image-(amd64|arm64|i386|cloud-|rt-)/ {print $1}' \
  | sort -V)
total=$(printf '%%s\n' "$imgs" | grep -c . || true)
echo "=== Kernel retention check (keeping up to %d kernels, ${running:-$(uname -r)} always protected) ==="
if [ "$total" -le %d ]; then
  echo "Only ${total} versioned kernels installed; nothing to prune."
else
  excess=$((total - %d))
  pruned=0
  running_k="${running:-$(uname -r)}"
  for pkg in $imgs; do
    [ "$excess" -le 0 ] && break
    kver="${pkg#linux-image-}"
    if [ "$kver" = "$running_k" ]; then
      continue
    fi
    if printf '%%s\n' "$held_pkgs" | grep -qx "$pkg"; then
      echo "Skipping held kernel package: $pkg"
      continue
    fi
    hdr="linux-headers-${kver}"
    echo "Pruning oldest kernel: $pkg (and $hdr if present)"
    if command -v dkms >/dev/null 2>&1; then
      for m in $(dkms status -k "$kver" 2>/dev/null | awk -F',' '{print $1}' | sort -u); do
        dkms remove "$m" -k "$kver" --all 2>/dev/null || true
      done
    fi
    apt-get purge -y "$pkg" "$hdr" 2>/dev/null || apt-get purge -y "$pkg" || true
    rm -rf "/lib/modules/${kver}" 2>/dev/null || true
    excess=$((excess - 1))
    pruned=$((pruned + 1))
  done
  if [ "$pruned" -gt 0 ]; then
    apt-get autoremove -y || true
  fi
fi`, keep, keep, keep)
}

func validatePkgTarget(target string) error {
	target = strings.TrimSpace(target)
	if target == "" || !pkgNameRe.MatchString(target) {
		return errors.New("invalid package or application name")
	}
	return nil
}

func checkUpdateHealth(ctx context.Context) UpdateHealth {
	h := UpdateHealth{}
	if hasCmd("dpkg") {
		out, err := runShort(ctx, 10*time.Second, "dpkg", "--audit")
		if err != nil || strings.TrimSpace(out) != "" {
			h.Issues = append(h.Issues, "Interrupted or half-configured dpkg packages detected")
		}
	}
	if hasCmd("apt-get") {
		out, err := runShort(ctx, 12*time.Second, "apt-get", "check")
		msg := firstLine(strings.TrimSpace(out))
		if msg == "" && err != nil {
			msg = firstLine(err.Error())
		}
		if err != nil && !strings.Contains(strings.ToLower(msg), "permission denied") && !strings.Contains(strings.ToLower(msg), "could not open lock file") {
			h.Issues = append(h.Issues, "APT dependency check failed: "+msg)
		}
	}
	if entries, err := os.ReadDir("/var/lib/apt/lists/partial"); err == nil && len(entries) > 0 {
		h.Issues = append(h.Issues, fmt.Sprintf("%d incomplete APT list file(s) in partial cache", len(entries)))
	}
	if out, err := runShort(ctx, 5*time.Second, "df", "-Pm", "/var", "/boot"); err == nil {
		for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if i == 0 {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 6 {
				continue
			}
			availMB, perr := strconv.Atoi(fields[3])
			mount := fields[5]
			if perr != nil {
				continue
			}
			if mount == "/boot" && availMB < 128 {
				h.Issues = append(h.Issues, fmt.Sprintf("Low disk space on /boot (%d MB free)", availMB))
			} else if mount == "/var" && availMB < 512 {
				h.Issues = append(h.Issues, fmt.Sprintf("Low disk space on /var (%d MB free)", availMB))
			}
		}
	}
	h.Broken = len(h.Issues) > 0
	return h
}

func rewriteDesktopExecInGo(oldDesktop, oldPath, newPath string) {
	b, err := os.ReadFile(oldDesktop)
	if err != nil {
		return
	}
	updated := strings.ReplaceAll(string(b), oldPath, newPath)
	_ = os.WriteFile(oldDesktop, []byte(updated), 0o644)
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func buildCommand(req ActionRequest) (string, []string, error) {
	switch req.Action {
	case "hold-kernel":
		return wrapPrivilegedCmd("apt-mark", append([]string{"hold"}, kernelHoldP...)...)

	case "unhold-kernel":
		return wrapPrivilegedCmd("apt-mark", append([]string{"unhold"}, kernelHoldP...)...)

	case "fix-updates":
		script := `set -e
echo "=== Step 1: Finishing any interrupted dpkg configurations ==="
dpkg --configure -a
echo "=== Step 2: Repairing broken dependencies ==="
apt-get -f install -y
echo "=== Step 3: Clearing partial APT list cache & refreshing ==="
rm -f /var/lib/apt/lists/partial/* 2>/dev/null || true
apt-get update
echo "=== Step 4: Verifying package database ==="
dpkg --audit
apt-get check
echo "=== Repair complete: APT and dpkg look healthy. ==="`
		return wrapPrivilegedScript(script)

	case "clean-unused":
		var script strings.Builder
		script.WriteString("set -e\n")
		script.WriteString("apt-get autoremove -y\n")
		script.WriteString("apt-get autoclean\n")
		if hasCmd("flatpak") {
			script.WriteString("flatpak uninstall --unused -y || true\n")
		}
		script.WriteString("echo 'Cleanup complete.'\n")
		return wrapPrivilegedScript(script.String())

	case "setup-flatpak":
		script := "set -e\napt-get update\napt-get install -y flatpak\nflatpak remote-add --if-not-exists flathub https://dl.flathub.org/repo/flathub.flatpakrepo\necho 'Flatpak installed and Flathub enabled.'"
		return wrapPrivilegedScript(script)

	case "setup-flathub":
		if !hasCmd("flatpak") {
			return "", nil, errors.New("flatpak is not installed yet")
		}
		return "flatpak", []string{"remote-add", "--if-not-exists", "flathub", "https://dl.flathub.org/repo/flathub.flatpakrepo"}, nil

	case "setup-snap":
		script := "set -e\napt-get update\napt-get install -y snapd\nsnap install core\necho 'Snapd installed and core runtime initialized.'"
		return wrapPrivilegedScript(script)

	case "track-appimage":
		base, _, err := safeAppImageBase(req.Target)
		if err != nil {
			return "", nil, err
		}
		val := strings.TrimSpace(req.Extra)
		if val == "" {
			return "", nil, errors.New("enter owner/repo or direct .AppImage URL")
		}
		meta := loadAppImageMeta()
		entry := meta[base]
		if ghRepoRe.MatchString(val) {
			entry.GitHubRepo = val
			entry.SourceURL = ""
		} else if parsed, perr := url.Parse(val); perr == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
			entry.SourceURL = parsed.String()
			entry.GitHubRepo = ""
		} else {
			return "", nil, errors.New("must be GitHub owner/repo or http(s)://... URL")
		}
		meta[base] = entry
		saveAppImageMeta(meta)
		return "echo", []string{fmt.Sprintf("Saved update source (%s) for %s", val, base)}, nil

	case "desktop-appimage":
		base, fullPath, err := safeAppImageBase(req.Target)
		if err != nil {
			return "", nil, err
		}
		if _, err := os.Stat(fullPath); err != nil {
			return "", nil, errors.New("AppImage file not found")
		}
		_ = os.Chmod(fullPath, 0o755)
		ctx, cancel := context.WithTimeout(context.Background(), 28*time.Second)
		dispName, extractedIcon := inspectAppImageMetadata(ctx, fullPath, base)
		cancel()

		meta := loadAppImageMeta()
		entry := meta[base]
		entry.Title = dispName
		if extractedIcon != "" {
			entry.IconPath = extractedIcon
		}
		meta[base] = entry
		saveAppImageMeta(meta)

		iconField := "application-x-executable"
		if entry.IconPath != "" {
			iconField = entry.IconPath
		}

		dPath := desktopFilePath(base)
		_ = os.MkdirAll(filepath.Dir(dPath), 0o755)
		dispName = strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(dispName))
		comment := extractAppImageComment(fullPath, dispName+" AppImage")
		content := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=%s\nComment=%s\nExec=%q\nIcon=%s\nTerminal=false\nCategories=Utility;\n", dispName, comment, fullPath, iconField)
		if err := os.WriteFile(dPath, []byte(content), 0o644); err != nil {
			return "", nil, err
		}
		refreshDesktopDatabase()
		return "echo", []string{fmt.Sprintf("Added '%s' to application menu (%s)", dispName, dPath)}, nil

	case "launch-appimage":
		base, fullPath, err := safeAppImageBase(req.Target)
		if err != nil {
			return "", nil, err
		}
		if _, err := os.Stat(fullPath); err != nil {
			return "", nil, errors.New("AppImage file not found")
		}
		_ = os.Chmod(fullPath, 0o755)
		script := fmt.Sprintf("nohup %s >/dev/null 2>&1 &\necho 'Launched %s'", shQuote(fullPath), base)
		return "sh", []string{"-c", script}, nil

	case "trial-reboot", "boot-kernel":
		kver := strings.TrimSpace(req.Target)
		if kver == "" || !pkgNameRe.MatchString(kver) {
			return "", nil, errors.New("invalid target kernel version")
		}
		script := fmt.Sprintf(`set -e
KVER=%s
ENTRY=$(awk -F"'" -v k="Linux $KVER" '
  /^submenu / { sub_id = $4 }
  /menuentry / && index($2, k) > 0 && index($2, "recovery") == 0 {
    if (sub_id != "") print sub_id ">" $4; else print $4;
    exit
  }
' /boot/grub/grub.cfg)
if [ ! -r /boot/grub/grub.cfg ]; then
  echo "Cannot read /boot/grub/grub.cfg" >&2
  exit 1
fi
if [ -z "$ENTRY" ]; then
  echo "Could not find a GRUB entry for $KVER in /boot/grub/grub.cfg" >&2
  exit 1
fi
echo "Setting one-shot boot entry: $ENTRY"
grub-reboot "$ENTRY"
echo "Rebooting into $KVER..."
systemctl reboot`, shQuote(kver))
		return wrapPrivilegedScript(script)

	case "prune-kernels":
		keepN := loadConfig().EffectiveKeepKernels()
		if keepN <= 0 {
			keepN = 3
		}
		script := "set -e\nrunning=$(uname -r)\n" + buildPruneOldKernelsScript(keepN)
		return wrapPrivilegedScript(script)

	case "stage-kernel":
		kver := strings.TrimSpace(req.Target)
		if kver == "" || !pkgNameRe.MatchString(kver) {
			return "", nil, errors.New("invalid target kernel version")
		}
		cfg := loadConfig()
		imgPkg := "linux-image-" + kver
		hdrPkg := "linux-headers-" + kver
		var modChecks strings.Builder
		for _, m := range cfg.DKMSModules {
			pat := regexp.QuoteMeta(m)
			if m == "wl" {
				pat = "(broadcom-sta|wl)"
			} else if m == "nvidia" {
				pat = "nvidia[^,]*"
			}
			modChecks.WriteString(fmt.Sprintf(`  if ! printf '%%s\n' "$st" | grep -F ", %s," | grep -E "^%s/.*: installed$" >/dev/null 2>&1; then
    echo "FLAGGED: %s DKMS build missing for %s" >&2
    failed=1
  fi
`, kver, pat, m, kver))
		}
		script := fmt.Sprintf(`set -e
running=$(uname -r)
echo "=== Step 1: Staging %s and %s alongside $running ==="
apt-get update
if [ -d /boot/efi ] && command -v df >/dev/null 2>&1; then
  efi_free_mb=$(df -Pm /boot/efi 2>/dev/null | awk 'NR==2 {print $4}')
  if [ -n "$efi_free_mb" ] && [ "$efi_free_mb" -lt 32 ]; then
    echo "WARN: /boot/efi has only ${efi_free_mb} MB free; kernel/initramfs updates may fail." >&2
  fi
fi
apt-get install -y %s %s
if [ -e "/boot/initrd.img-%s" ] && command -v lsinitramfs >/dev/null 2>&1; then
  if ! lsinitramfs "/boot/initrd.img-%s" >/dev/null 2>&1; then
    echo "WARN: initrd.img-%s failed integrity check; verify before rebooting." >&2
  fi
fi

echo "=== Step 2: Verifying DKMS driver builds for %s ==="
if command -v dkms >/dev/null 2>&1; then
  if ! dkms autoinstall -k %s; then
    echo "WARN: dkms autoinstall returned non-zero for %s; inspecting status..." >&2
  fi
  st=$(dkms status -k %s 2>/dev/null || dkms status)
  printf '%%s\n' "$st"
  failed=0
%s  if printf '%%s\n' "$st" | grep -F ", %s," | grep -viE ": installed$" >/dev/null 2>&1; then
    echo "FLAGGED: one or more DKMS modules failed to build for %s" >&2
    failed=1
  fi
  if [ "$failed" -ne 0 ]; then
    echo "=== Rolling back failed staged kernel %s so hardware drivers stay safe ===" >&2
    for m in $(dkms status -k %s 2>/dev/null | awk -F',' '{print $1}' | sort -u); do
      dkms remove "$m" -k %s --all 2>/dev/null || true
    done
    apt-get purge -y %s %s || true
    exit 1
  fi
fi
echo "=== Step 3: SUCCESS — %s passed all DKMS checks! ==="`,
			imgPkg, hdrPkg, imgPkg, hdrPkg, kver, kver, kver,
			kver, kver, kver, kver, modChecks.String(), kver, kver,
			kver, kver, kver, imgPkg, hdrPkg, kver)
		return wrapPrivilegedScript(script)

	case "purge-kernel":
		kver := strings.TrimSpace(req.Target)
		if kver == "" || !pkgNameRe.MatchString(kver) {
			return "", nil, errors.New("invalid kernel version")
		}
		script := fmt.Sprintf(`set -e
running=$(uname -r)
if [ "%s" = "$running" ]; then
  echo "Refusing to remove the currently running kernel ($running)." >&2
  exit 1
fi
if command -v dkms >/dev/null 2>&1; then
  for m in $(dkms status -k %s 2>/dev/null | awk -F',' '{print $1}' | sort -u); do
    dkms remove "$m" -k %s --all 2>/dev/null || true
  done
fi
apt-get purge -y linux-image-%s linux-headers-%s || true
apt-get autoremove -y
rm -rf /lib/modules/%s 2>/dev/null || true
echo "Removed kernel %s."`, kver, kver, kver, kver, kver, kver, kver)
		return wrapPrivilegedScript(script)

	case "update-all", "safe-update":
		var preSteps string
		var postSteps string
		kctx, kcancel := context.WithTimeout(context.Background(), 15*time.Second)
		krep := evaluateKernelsAndDKMS(kctx, false)
		kcancel()
		preSteps = "running=$(uname -r)\n"
		if krep.Available.HasUpdate && krep.Available.TargetUname != "" && pkgNameRe.MatchString(krep.Available.TargetUname) {
			tk := krep.Available.TargetUname
			imgPkg := "linux-image-" + tk
			hdrPkg := "linux-headers-" + tk
			preSteps += fmt.Sprintf(`echo "=== Pre-flight Kernel Safety Check: testing DKMS drivers on %s ==="
apt-get update
if apt-get install -y %s %s; then
  dkms_ok=1
  if command -v dkms >/dev/null 2>&1; then
    if ! dkms autoinstall -k %s; then
      echo "WARN: dkms autoinstall returned non-zero for %s during pre-flight" >&2
    fi
    st=$(dkms status -k %s 2>/dev/null || dkms status)
    if printf '%%s\n' "$st" | grep -F ", %s," | grep -viE ": installed$" >/dev/null 2>&1; then
      dkms_ok=0
    fi
  fi
  if [ "$dkms_ok" -eq 1 ]; then
    echo "=== Kernel %s verified clean with all DKMS drivers — promoting safely! ==="
  else
    echo "=== Kernel %s failed a DKMS driver build — rolling back & keeping current kernel safe ==="
    if command -v dkms >/dev/null 2>&1; then
      for m in $(dkms status -k %s 2>/dev/null | awk -F',' '{print $1}' | sort -u); do
        dkms remove "$m" -k %s --all 2>/dev/null || true
      done
    fi
    apt-get purge -y %s %s || true
    rm -rf "/lib/modules/%s" 2>/dev/null || true
  fi
fi
`, tk, imgPkg, hdrPkg, tk, tk, tk, tk, tk, tk, tk, tk, imgPkg, hdrPkg, tk)
		}
		pruneBlock := ""
		if req.Action == "update-all" {
			if keepN := loadConfig().EffectiveKeepKernels(); keepN > 0 {
				pruneBlock = "\n" + buildPruneOldKernelsScript(keepN) + "\n"
			}
		}
		postSteps = fmt.Sprintf(`
if command -v dkms >/dev/null 2>&1; then
  if dkms status | grep -viE ": installed$" | grep -q .; then
    echo "FLAGGED: incomplete DKMS build detected." >&2
    exit 1
  fi
fi
running=$(uname -r)
%secho "Update complete: system & hardware drivers verified."`, pruneBlock)

		var body string
		switch req.Source {
		case "apt", "custom-repo":
			body = preSteps + "apt-get update && apt-get upgrade -y\n"
		case "flatpak":
			return "flatpak", []string{"update", "-y"}, nil
		case "snap":
			return wrapPrivilegedCmd("snap", "refresh")
		default:
			body += preSteps + "apt-get update && apt-get upgrade -y\n"
			if hasCmd("flatpak") {
				body += "flatpak update -y\n"
			}
			if hasCmd("snap") {
				body += "snap refresh\n"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			ais := fetchAppImages(ctx, true)
			cancel()
			dir := appImageDir()

			for _, ai := range ais {
				if ai.UpdateState == "update-available" && ai.UpdateURL != "" {
					if u, err := url.Parse(ai.UpdateURL); err == nil {
						fname := filepath.Base(u.Path)
						dest := filepath.Join(dir, fname)
						oldPath := filepath.Join(dir, ai.Name)
						body += fmt.Sprintf("curl -fL --progress-bar %s -o %s && chmod +x %s\n", shQuote(u.String()), shQuote(dest), shQuote(dest))
						if fname != ai.Name {
							body += fmt.Sprintf("if [ -s %s ]; then rm -f %s; fi\n", shQuote(dest), shQuote(oldPath))
						}
					}
				}
			}

		}
		return wrapPrivilegedScript("set -e\n" + body + postSteps)

	case "install":
		if err := validatePkgTarget(req.Target); err != nil {
			return "", nil, err
		}
		switch req.Source {
		case "apt", "custom-repo":
			script := fmt.Sprintf("set -e\napt-get update\napt-get install -y %s", req.Target)
			return wrapPrivilegedScript(script)
		case "flatpak":
			return "flatpak", []string{"install", "-y", "flathub", req.Target}, nil
		case "snap":
			script := fmt.Sprintf(`out=$(snap install %s 2>&1) && { printf '%%s\n' "$out"; exit 0; }
printf '%%s\n' "$out"
if printf '%%s\n' "$out" | grep -qi "classic"; then
  echo "Retrying with --classic confinement..."
  exec snap install %s --classic
fi
exit 1`, req.Target, req.Target)
			return wrapPrivilegedScript(script)
		default:
			return "", nil, errors.New("specify source apt, custom-repo, flatpak, or snap")
		}

	case "install-appimage-url":
		u, err := url.Parse(strings.TrimSpace(req.Target))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || !strings.HasSuffix(strings.ToLower(u.Path), ".appimage") {
			return "", nil, errors.New("provide a valid http(s) URL ending in .AppImage")
		}
		fname, dest, err := safeAppImageBase(filepath.Base(u.Path))
		if err != nil {
			return "", nil, err
		}

		meta := loadAppImageMeta()
		prev := AppImageMeta{}
		if req.Replace != "" {
			oldBase, _, rerr := safeAppImageBase(req.Replace)
			if rerr == nil {
				prev = meta[oldBase]
				delete(meta, oldBase)
			}
		}
		if prev.GitHubRepo != "" {
			meta[fname] = prev
		} else {
			meta[fname] = AppImageMeta{SourceURL: u.String()}
		}
		saveAppImageMeta(meta)

		var rmOld string
		if req.Replace != "" {
			oldBase, oldPath, rerr := safeAppImageBase(req.Replace)
			if rerr == nil && oldBase != fname {
				oldDesktop := desktopFilePath(oldBase)
				rewriteDesktopExecInGo(oldDesktop, oldPath, dest)
				rmOld = fmt.Sprintf("rm -f %s\n", shQuote(oldPath))
			}
		}
		script := fmt.Sprintf("set -e\ncurl -fL --progress-bar %s -o %s\nchmod +x %s\n%secho 'Installed AppImage to %s'", shQuote(u.String()), shQuote(dest), shQuote(dest), rmOld, dest)
		return "sh", []string{"-c", script}, nil

	case "remove":
		switch req.Source {
		case "apt", "custom-repo":
			if err := validatePkgTarget(req.Target); err != nil {
				return "", nil, err
			}
			return wrapPrivilegedCmd("apt-get", "remove", "-y", req.Target)
		case "flatpak":
			if err := validatePkgTarget(req.Target); err != nil {
				return "", nil, err
			}
			return "flatpak", []string{"uninstall", "-y", "--noninteractive", req.Target}, nil
		case "snap":
			if err := validatePkgTarget(req.Target); err != nil {
				return "", nil, err
			}
			return wrapPrivilegedCmd("snap", "remove", req.Target)
		case "appimage":
			base, targetPath, err := safeAppImageBase(req.Target)
			if err != nil {
				return "", nil, err
			}
			meta := loadAppImageMeta()
			if meta[base].IconPath != "" {
				_ = os.Remove(meta[base].IconPath)
			}
			delete(meta, base)
			saveAppImageMeta(meta)
			_ = os.Remove(desktopFilePath(base))
			refreshDesktopDatabase()
			return "rm", []string{"-fv", targetPath}, nil
		default:
			return "", nil, errors.New("unknown package source")
		}

	default:
		return "", nil, errors.New("unknown action")
	}
}

func formatCmdEcho(bin string, args []string) string {
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, bin)
	for _, a := range args {
		if strings.ContainsAny(a, " \t\n'\"") {
			parts = append(parts, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
		} else {
			parts = append(parts, a)
		}
	}
	return "$ " + strings.Join(parts, " ")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func requireSameOriginMutation(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if u, err := url.Parse(origin); err == nil {
			host := u.Hostname()
			if host != "127.0.0.1" && host != "localhost" && host != "::1" && u.Host != r.Host {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request blocked"})
				return false
			}
		}
	}
	tok := strings.TrimSpace(r.Header.Get("X-DAH-Token"))
	if tok == "" || tok != csrfToken {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing or invalid CSRF token"})
		return false
	}
	return true
}

func streamJobToResponse(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sendEvent := func(event, payload string) {
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(b))
		flusher.Flush()
	}

	snap, running, ch := activeJob.subscribe()
	defer activeJob.unsubscribe(ch)

	for _, line := range snap {
		sendEvent("log", line)
	}
	if !running {
		sendEvent("done", "Finished.")
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case line, open := <-ch:
			if !open {
				sendEvent("done", "Finished.")
				return
			}
			sendEvent("log", line)
		}
	}
}

func startBackgroundJob(req ActionRequest, bin string, args []string) bool {
	label := req.Action
	if req.Target != "" {
		label += " (" + req.Target + ")"
	}
	if !activeJob.start(label) {
		return false
	}

	go func() {
		activeJob.appendLine("--- starting " + label + " (runs in background if tab closes) ---")
		activeJob.appendLine(formatCmdEcho(bin, args))

		bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		activeJob.mu.Lock()
		activeJob.cancel = cancel
		activeJob.mu.Unlock()

		cmd := exec.CommandContext(bgCtx, bin, args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8", "LANG=C.UTF-8", "DEBIAN_FRONTEND=noninteractive")
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw

		if err := cmd.Start(); err != nil {
			_ = pw.Close()
			_ = pr.Close()
			activeJob.finish("Failed to start command: " + err.Error())
			return
		}

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- cmd.Wait()
			_ = pw.Close()
		}()

		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			activeJob.appendLine(scanner.Text())
		}

		werr := <-waitCh
		if werr != nil {
			if errors.Is(bgCtx.Err(), context.Canceled) {
				activeJob.finish("CANCELED.")
			} else {
				activeJob.finish("ERROR: command failed (" + werr.Error() + ")")
			}
		} else {
			activeJob.finish("Finished.")
		}

		if req.Action == "safe-update" || req.Action == "update-all" || req.Action == "hold-kernel" || req.Action == "unhold-kernel" || req.Action == "stage-kernel" || req.Action == "purge-kernel" {
			kctx, kcancel := context.WithTimeout(context.Background(), 20*time.Second)
			shouldHold := autoHoldEnabled() && werr == nil && req.Action != "unhold-kernel" && req.Action != "hold-kernel"
			rep := evaluateKernelsAndDKMS(kctx, shouldHold)
			kcancel()
			if len(rep.Flagged) > 0 {
				activeJob.appendLine("FLAGGED kernels: " + strings.Join(rep.Flagged, "; "))
			}
		}
	}()

	return true
}

func findIconFileByKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if filepath.IsAbs(key) {
		if info, err := os.Stat(key); err == nil && !info.IsDir() {
			return key
		}
		return ""
	}
	cleanKey := filepath.Base(key)
	ext := strings.ToLower(filepath.Ext(cleanKey))
	stem := cleanKey
	if ext == ".png" || ext == ".svg" || ext == ".xpm" {
		stem = strings.TrimSuffix(cleanKey, filepath.Ext(cleanKey))
	}
	for _, p := range []string{
		filepath.Join("/usr/share/pixmaps", cleanKey),
		filepath.Join("/usr/share/pixmaps", stem+".png"),
		filepath.Join("/usr/share/pixmaps", stem+".svg"),
	} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	bestPath := ""
	bestScore := -1
	iconRoots := []string{
		"/usr/share/icons/hicolor",
		"/usr/share/icons/Adwaita",
		"/usr/share/icons",
		"/var/lib/flatpak/exports/share/icons/hicolor",
		"/var/lib/flatpak/exports/share/icons",
		"/var/lib/snapd/desktop/icons",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		iconRoots = append(iconRoots,
			filepath.Join(home, ".local/share/flatpak/exports/share/icons/hicolor"),
			filepath.Join(home, ".local/share/flatpak/exports/share/icons"),
		)
	}
	for _, root := range iconRoots {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			fName := d.Name()
			fExt := strings.ToLower(filepath.Ext(fName))
			if fExt != ".png" && fExt != ".svg" {
				return nil
			}
			if strings.TrimSuffix(fName, filepath.Ext(fName)) != stem {
				return nil
			}
			score := 0
			if fExt == ".svg" || strings.Contains(p, "/scalable/") {
				score += 100000
			} else if info, ierr := d.Info(); ierr == nil {
				score += int(info.Size())
			}
			if strings.Contains(p, "/apps/") {
				score += 25000
			}
			if score > bestScore {
				bestScore = score
				bestPath = p
			}
			return nil
		})
		if bestPath != "" {
			return bestPath
		}
	}
	return ""
}

func resolveAppIconPath(name, source string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	if source == "appimage" {
		meta := loadAppImageMeta()
		if entry, ok := meta[base]; ok && entry.IconPath != "" {
			absIcons, _ := filepath.Abs(appImageIconsDir())
			absIcon, _ := filepath.Abs(entry.IconPath)
			if strings.HasPrefix(absIcon, absIcons+string(os.PathSeparator)) {
				if info, err := os.Stat(absIcon); err == nil && !info.IsDir() {
					return absIcon
				}
			}
		}
	}
	desktopDirs := []string{
		"/usr/share/applications",
		"/usr/local/share/applications",
		"/var/lib/flatpak/exports/share/applications",
		"/var/lib/snapd/desktop/applications",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		desktopDirs = append(desktopDirs, filepath.Join(home, ".local/share/flatpak/exports/share/applications"))
	}
	for _, dir := range desktopDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".desktop") {
				continue
			}
			full := filepath.Join(dir, e.Name())
			_, iconKey := parseDesktopFields(full)
			if iconKey == "" {
				continue
			}
			lowBase := strings.ToLower(strings.TrimSuffix(e.Name(), ".desktop"))
			lowName := strings.ToLower(base)
			if lowBase == lowName || strings.HasPrefix(lowBase, lowName+"-") || strings.Contains(lowBase, lowName) {
				if found := findIconFileByKey(iconKey); found != "" {
					return found
				}
			}
		}
	}
	return findIconFileByKey(base)
}

func serveIconHandler(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	source := r.URL.Query().Get("source")
	iconPath := resolveAppIconPath(name, source)
	if iconPath == "" {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(iconPath))
	switch ext {
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".xpm":
		w.Header().Set("Content-Type", "image/x-xpixmap")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, iconPath)
}

func main() {
	addr := "127.0.0.1:8750"
	if v := strings.TrimSpace(os.Getenv("DAH_ADDR")); v != "" {
		addr = v
	}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() && os.Getenv("DAH_ALLOW_REMOTE") != "1" {
			log.Printf("WARNING: DAH_ADDR=%s binds outside loopback without authentication; set DAH_ALLOW_REMOTE=1 to acknowledge", addr)
		}
	}

	go func() {
		initCtx, initCancel := context.WithTimeout(context.Background(), 20*time.Second)
		evaluateKernelsAndDKMS(initCtx, false)
		initCancel()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			tctx, tcancel := context.WithTimeout(context.Background(), 20*time.Second)
			evaluateKernelsAndDKMS(tctx, false)
			tcancel()
		}
	}()

	mux := http.NewServeMux()
	defaultSimple := strings.EqualFold(strings.TrimSpace(os.Getenv("DAH_SIMPLE")), "1") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("DAH_SIMPLE")), "true")
	for _, arg := range os.Args[1:] {
		if arg == "--simple" || arg == "-simple" {
			defaultSimple = true
		}
	}

	mux.HandleFunc("/api/icon", serveIconHandler)

	mux.HandleFunc("/api/mode", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"simple":    defaultSimple,
			"csrfToken": csrfToken,
			"privilege": detectPrivilegeInfo(),
		})
	})

	mux.HandleFunc("/dah-icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(dahIconPNG)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		data, err := webFS.ReadFile("web/index.html")
		if err != nil {
			http.Error(w, "failed to load UI", http.StatusInternalServerError)
			return
		}
		htmlStr := strings.Replace(string(data), "</head>", fmt.Sprintf(`<meta name="dah-csrf" content="%s">`+"\n</head>", csrfToken), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(htmlStr))
	})

	mux.HandleFunc("/api/pick-folder", handlePickFolder)
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, loadConfig())
			return
		}
		if r.Method == http.MethodPost {
			if !requireSameOriginMutation(w, r) {
				return
			}
			var req struct {
				AppConfig
				CreateDir     bool  `json:"createDir"`
				MoveAppImages *bool `json:"moveAppImages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
				return
			}
			prevCfg := loadConfig()
			oldDir := expandHome(prevCfg.AppImageDir)
			newDir := expandHome(req.AppImageDir)
			movedCount := 0

			if newDir != "" && newDir != oldDir {
				info, err := os.Stat(newDir)
				if err != nil {
					if os.IsNotExist(err) {
						if !req.CreateDir {
							writeJSON(w, http.StatusConflict, map[string]any{
								"needsCreate": true,
								"newDir":      newDir,
								"error":       "Directory does not exist: " + newDir,
							})
							return
						}
						if err := os.MkdirAll(newDir, 0o755); err != nil {
							writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Could not create directory: " + err.Error()})
							return
						}
					} else {
						writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
						return
					}
				} else if !info.IsDir() {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Path is not a directory: " + newDir})
					return
				}

				var appImages []string
				if entries, err := os.ReadDir(oldDir); err == nil {
					for _, e := range entries {
						if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".appimage") {
							appImages = append(appImages, e.Name())
						}
					}
				}
				if len(appImages) > 0 && req.MoveAppImages == nil {
					writeJSON(w, http.StatusConflict, map[string]any{
						"needsMoveConfirm": true,
						"count":            len(appImages),
						"oldDir":           oldDir,
						"newDir":           newDir,
					})
					return
				}
				if len(appImages) > 0 && req.MoveAppImages != nil && *req.MoveAppImages {
					for _, name := range appImages {
						src := filepath.Join(oldDir, name)
						dst := filepath.Join(newDir, name)
						if err := os.Rename(src, dst); err != nil {
							if b, rerr := os.ReadFile(src); rerr == nil {
								if werr := os.WriteFile(dst, b, 0o755); werr == nil {
									_ = os.Remove(src)
								}
							}
						}
						rewriteDesktopExecInGo(desktopFilePath(name), src, dst)
						movedCount++
					}
					if movedCount > 0 {
						refreshDesktopDatabase()
					}
				}
			}

			if err := saveConfig(req.AppConfig); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			kctx, kcancel := context.WithTimeout(r.Context(), 15*time.Second)
			evaluateKernelsAndDKMS(kctx, false)
			kcancel()
			out := loadConfig()
			writeJSON(w, http.StatusOK, map[string]any{
				"appImageDir": out.AppImageDir,
				"dkmsModules": out.DKMSModules,
				"movedCount":  movedCount,
			})
			return
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST required"})
	})

	mux.HandleFunc("/api/kernel", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if r.URL.Query().Get("fresh") == "1" {
			writeJSON(w, http.StatusOK, evaluateKernelsAndDKMS(ctx, false))
			return
		}
		writeJSON(w, http.StatusOK, getCachedOrFreshKernel(ctx, 25*time.Second))
	})

	mux.HandleFunc("/api/updates", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
		defer cancel()
		refresh := r.URL.Query().Get("refresh") == "1"

		var errsMu sync.Mutex
		var errs []string
		addErr := func(msg string) {
			if msg == "" {
				return
			}
			errsMu.Lock()
			errs = append(errs, msg)
			errsMu.Unlock()
		}

		var aptList, customList, fpList, snapList, aiList []PackageItem
		var fpInst, fhEnabled, snapInst bool
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			var aErr string
			aptList, customList, aErr = fetchAptUpdates(ctx, refresh)
			addErr(aErr)
		}()
		go func() {
			defer wg.Done()
			var fpErr string
			fpList, fpInst, fhEnabled, fpErr = fetchFlatpakUpdates(ctx)
			addErr(fpErr)
		}()
		go func() {
			defer wg.Done()
			var snapErr string
			snapList, snapInst, snapErr = fetchSnapUpdates(ctx)
			addErr(snapErr)
		}()
		go func() {
			defer wg.Done()
			aiList = fetchAppImages(ctx, true)
		}()
		wg.Wait()

		writeJSON(w, http.StatusOK, UpdatesResponse{
			Health:           checkUpdateHealth(ctx),
			CheckedAt:        time.Now().Format("2006-01-02 15:04:05"),
			Apt:              aptList,
			CustomRepo:       customList,
			Flatpak:          fpList,
			Snap:             snapList,
			AppImage:         aiList,
			AppImageDir:      appImageDir(),
			FlatpakInstalled: fpInst,
			FlathubEnabled:   fhEnabled,
			SnapInstalled:    snapInst,
			Errors:           errs,
		})
	})

	mux.HandleFunc("/api/installed", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
		defer cancel()
		items, errs := fetchInstalled(ctx)
		writeJSON(w, http.StatusOK, map[string]any{
			"items":  items,
			"errors": errs,
		})
	})

	mux.HandleFunc("/api/sources", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{
			"flatpak": hasCmd("flatpak"),
			"snap":    hasCmd("snap"),
		})
	})

	mux.HandleFunc("/api/featured", func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		writeJSON(w, http.StatusOK, buildFeaturedStore(ctx, force))
	})

	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		src := r.URL.Query().Get("source")
		ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
		defer cancel()
		items, errs := searchPackages(ctx, q, src)
		writeJSON(w, http.StatusOK, map[string]any{
			"query":  q,
			"source": src,
			"items":  items,
			"errors": errs,
		})
	})

	mux.HandleFunc("/api/app-details", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
		defer cancel()
		src := r.URL.Query().Get("source")
		id := r.URL.Query().Get("id")
		details, err := fetchAppDetails(ctx, src, id)
		if err != nil {
			status := http.StatusBadGateway
			if strings.Contains(err.Error(), "returned 404") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]string{"error": err.Error(), "source": src, "id": id})
			return
		}
		writeJSON(w, http.StatusOK, details)
	})

	mux.HandleFunc("/api/remove-preview", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("target")
		src := r.URL.Query().Get("source")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		prev, err := previewPackageRemoval(ctx, src, q)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, prev)
	})

	mux.HandleFunc("/api/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
			return
		}
		if !requireSameOriginMutation(w, r) {
			return
		}
		activeJob.mu.Lock()
		cfn := activeJob.cancel
		running := activeJob.Running
		activeJob.mu.Unlock()
		if !running || cfn == nil {
			writeJSON(w, http.StatusOK, map[string]any{"cancelled": false})
			return
		}
		cfn()
		activeJob.appendLine("--- cancellation requested ---")
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
	})

	mux.HandleFunc("/api/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			streamJobToResponse(w, r)
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST required"})
			return
		}
		if !requireSameOriginMutation(w, r) {
			return
		}
		var req ActionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		bin, args, err := buildCommand(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if !startBackgroundJob(req, bin, args) {
			streamJobToResponse(w, r)
			return
		}
		streamJobToResponse(w, r)
	})

	home, _ := os.UserHomeDir()
	stateDir := filepath.Join(home, ".local", "state", "dah")
	_ = os.MkdirAll(stateDir, 0o755)

	log.Printf("DAH (Debian App Hub) listening on http://%s", addr)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}


// --- App Details (Flathub + Snapcraft) ---
type AppDetails struct {
	Source      string   `json:"source"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Icon        string   `json:"icon"`
	Screenshots []string `json:"screenshots"`
	Homepage    string   `json:"homepage,omitempty"`
}

type cachedAppDetails struct {
	data      AppDetails
	expiresAt time.Time
}

var (
	appDetailsMu    sync.Mutex
	appDetailsCache = map[string]cachedAppDetails{}
)

func dahFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func dahStripMarkup(s string) string {
	s = strings.ReplaceAll(s, "</p>", "\n\n")
	s = strings.ReplaceAll(s, "</li>", "\n")
	s = strings.ReplaceAll(s, "<li>", "• ")
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func fetchAppDetails(ctx context.Context, source, id string) (AppDetails, error) {
	source = strings.ToLower(strings.TrimSpace(source))
	id = strings.TrimSpace(id)
	if id == "" {
		return AppDetails{}, errors.New("missing app id")
	}

	key := source + ":" + id
	appDetailsMu.Lock()
	if entry, ok := appDetailsCache[key]; ok && time.Now().Before(entry.expiresAt) {
		appDetailsMu.Unlock()
		return entry.data, nil
	}
	appDetailsMu.Unlock()

	client := &http.Client{Timeout: 8 * time.Second}
	var out AppDetails

	switch source {
	case "flatpak":
		u := "https://flathub.org/api/v2/appstream/" + url.PathEscape(id)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return out, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return out, err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			srchURL := "https://flathub.org/api/v2/search/apps?q=" + url.QueryEscape(id)
			sReq, sErr := http.NewRequestWithContext(ctx, http.MethodGet, srchURL, nil)
			if sErr != nil {
				return out, fmt.Errorf("flathub returned 404")
			}
			sResp, sErr := client.Do(sReq)
			if sErr != nil {
				return out, fmt.Errorf("flathub returned 404")
			}
			defer sResp.Body.Close()
			var srch struct {
				Hits []struct {
					AppID string `json:"app_id"`
					Name  string `json:"name"`
				} `json:"hits"`
			}
			if sResp.StatusCode != http.StatusOK || json.NewDecoder(sResp.Body).Decode(&srch) != nil || len(srch.Hits) == 0 || srch.Hits[0].AppID == "" {
				return out, fmt.Errorf("flathub returned 404")
			}
			id = srch.Hits[0].AppID
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://flathub.org/api/v2/appstream/"+url.PathEscape(id), nil)
			if err != nil {
				return out, err
			}
			resp, err = client.Do(req)
			if err != nil {
				return out, err
			}
			defer resp.Body.Close()
		}
		if resp.StatusCode != http.StatusOK {
			return out, fmt.Errorf("flathub returned %d", resp.StatusCode)
		}
		var payload struct {
			Name        string `json:"name"`
			Summary     string `json:"summary"`
			Description string `json:"description"`
			Icon        string `json:"icon"`
			URLs        struct {
				Homepage string `json:"homepage"`
			} `json:"urls"`
			Screenshots []struct {
				Sizes []struct {
					Src    string          `json:"src"`
					Width  json.RawMessage `json:"width"`
					Height json.RawMessage `json:"height"`
				} `json:"sizes"`
			} `json:"screenshots"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			return out, err
		}
		out = AppDetails{
			Source:      "flatpak",
			ID:          id,
			Name:        dahFirstNonEmpty(payload.Name, id),
			Summary:     payload.Summary,
			Description: dahStripMarkup(payload.Description),
			Icon:        payload.Icon,
			Homepage:    payload.URLs.Homepage,
		}
		for _, sc := range payload.Screenshots {
			bestSrc := ""
			bestArea := -1
			for _, sz := range sc.Sizes {
				if sz.Src == "" || strings.Contains(sz.Src, "/thumbnails/") {
					continue
				}
				var w, h int
				fmt.Sscanf(strings.Trim(strings.TrimSpace(string(sz.Width)), `"`), "%d", &w)
				fmt.Sscanf(strings.Trim(strings.TrimSpace(string(sz.Height)), `"`), "%d", &h)
				area := w * h
				if area > bestArea || (area == bestArea && bestSrc == "") {
					bestArea = area
					bestSrc = sz.Src
				}
			}
			if bestSrc == "" && len(sc.Sizes) > 0 {
				bestSrc = sc.Sizes[len(sc.Sizes)-1].Src
			}
			if bestSrc != "" {
				out.Screenshots = append(out.Screenshots, bestSrc)
			}
		}

	case "snap":
		u := "https://api.snapcraft.io/v2/snaps/info/" + url.PathEscape(id)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return out, err
		}
		req.Header.Set("Snap-Device-Series", "16")
		resp, err := client.Do(req)
		if err != nil {
			return out, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return out, fmt.Errorf("snapcraft returned %d", resp.StatusCode)
		}
		var payload struct {
			Name     string `json:"name"`
			SnapInfo struct {
				Title       string `json:"title"`
				Summary     string `json:"summary"`
				Description string `json:"description"`
				Website     string `json:"website"`
				Media       []struct {
					Type string `json:"type"`
					URL  string `json:"url"`
				} `json:"media"`
			} `json:"snap"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			return out, err
		}
		out = AppDetails{
			Source:      "snap",
			ID:          id,
			Name:        dahFirstNonEmpty(payload.SnapInfo.Title, payload.Name, id),
			Summary:     payload.SnapInfo.Summary,
			Description: payload.SnapInfo.Description,
			Homepage:    payload.SnapInfo.Website,
		}
		for _, m := range payload.SnapInfo.Media {
			switch m.Type {
			case "icon":
				if out.Icon == "" {
					out.Icon = m.URL
				}
			case "screenshot":
				out.Screenshots = append(out.Screenshots, m.URL)
			}
		}

	default:
		return out, errors.New("unsupported source")
	}

	appDetailsMu.Lock()
	appDetailsCache[key] = cachedAppDetails{
		data:      out,
		expiresAt: time.Now().Add(30 * time.Minute),
	}
	appDetailsMu.Unlock()
	return out, nil
}

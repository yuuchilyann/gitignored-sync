package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type ignoredItem struct {
	RelPath string
	SrcPath string
	RuleDir string
	Size    int64
	ModTime time.Time
}

type entry struct {
	Kind     string // group | file
	Key      string
	Display  string
	Count    int
	Size     int64
	Selected bool
}

type selectionPlan struct {
	Entries  []entry
	GroupMap map[string][]ignoredItem
	ItemMap  map[string]ignoredItem
}

type state int

const (
	stateSelect state = iota
	stateTarget
	stateConfirm
	stateDone
)

type model struct {
	st        state
	entries   []entry
	groupMap  map[string][]ignoredItem
	itemMap   map[string]ignoredItem
	filtered  []int
	cursor    int
	filter    string
	target    string
	confirmed bool
	dryRun    bool
	width     int
	height    int
	message   string

	selCount int
	selSize  int64
}

func main() {
	var source string
	var target string
	var dryRun bool

	flag.StringVar(&source, "source", "", "Source directory (default: current directory)")
	flag.StringVar(&target, "target", "", "Target directory")
	flag.BoolVar(&dryRun, "dry-run", false, "Dry run (no copy)")
	flag.Parse()

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to get cwd:", err)
		os.Exit(1)
	}

	sourceFromFlag := strings.TrimSpace(source) != ""
	if !sourceFromFlag {
		source = cwd
	}

	var sourceAbs string
	var repoRoot string
	var gitignores []string

	for {
		sourceAbs, err = filepath.Abs(source)
		if err != nil {
			fmt.Fprintln(os.Stderr, "failed to resolve source:", err)
			os.Exit(1)
		}

		if _, err := os.Stat(sourceAbs); err != nil {
			if sourceFromFlag {
				fmt.Fprintln(os.Stderr, "source not found:", err)
				os.Exit(1)
			}
			if src, perr := promptSourcePath(sourceAbs); perr == nil {
				source = src
				continue
			}
			os.Exit(1)
		}

		repoRoot, err = gitTopLevel(sourceAbs)
		if err != nil {
			if sourceFromFlag {
				fmt.Fprintln(os.Stderr, "git error:", err)
				os.Exit(1)
			}
			if src, perr := promptSourcePath(sourceAbs); perr == nil {
				source = src
				continue
			}
			os.Exit(1)
		}

		gitignores = findGitignoreFiles(repoRoot, sourceAbs)
		if len(gitignores) == 0 && !sourceFromFlag {
			if src, perr := promptSourcePath(sourceAbs); perr == nil {
				source = src
				continue
			}
			os.Exit(1)
		}
		break
	}

	fmt.Println("Source:", sourceAbs)
	fmt.Println("RepoRoot:", repoRoot)
	fmt.Println("")
	fmt.Println("Step 1/4: find .gitignore files")
	if len(gitignores) == 0 {
		fmt.Println("(no .gitignore found; still using git exclude-standard)")
	} else {
		for _, p := range gitignores {
			fmt.Println("-", p)
		}
	}

	ignoredGitRel, ignoredRules, err := gitIgnored(repoRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "git ignored error:", err)
		os.Exit(1)
	}

	items := buildIgnoredItems(sourceAbs, repoRoot, ignoredGitRel, ignoredRules)
	if len(items) == 0 {
		fmt.Println("")
		fmt.Println("Step 2/4: list ignored files")
		fmt.Println("No ignored files found.")
		return
	}

	plan := buildSelectionPlan(items)
	totalSize := sumSize(items)

	fmt.Println("")
	fmt.Println("Step 2/4: select ignored items")
	fmt.Printf("Total %d files, %s\n", len(items), formatBytes(totalSize))
	// fmt.Println("(bulk/ignored folders may be grouped, e.g. node_modules/*, Storage/*)")

	m := model{
		st:       stateSelect,
		entries:  plan.Entries,
		groupMap: plan.GroupMap,
		itemMap:  plan.ItemMap,
		target:   target,
		dryRun:   dryRun,
	}
	m.selCount, m.selSize = selectedSummary(m.entries)
	m.rebuildFilter()

	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tui error:", err)
		os.Exit(1)
	}

	fm, ok := finalModel.(model)
	if !ok {
		fmt.Fprintln(os.Stderr, "unexpected model")
		os.Exit(1)
	}

	if !fm.confirmed {
		fmt.Println("已取消。")
		return
	}

	selected := expandSelected(fm.entries, fm.groupMap, fm.itemMap)
	if len(selected) == 0 {
		fmt.Println("未選取任何項目。")
		return
	}

	targetAbs, err := filepath.Abs(fm.target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to resolve target:", err)
		os.Exit(1)
	}

	if _, err := os.Stat(targetAbs); err != nil {
		if dryRun {
			fmt.Fprintln(os.Stderr, "target not found (dry-run does not create):", targetAbs)
			os.Exit(1)
		}
		if err := os.MkdirAll(targetAbs, 0755); err != nil {
			fmt.Fprintln(os.Stderr, "failed to create target:", err)
			os.Exit(1)
		}
	}

	projectName := filepath.Base(sourceAbs)
	targetProjectRoot := filepath.Join(targetAbs, projectName)

	fmt.Println("")
	fmt.Println("Step 4/4: backup")
	fmt.Println("Target:", targetAbs)
	fmt.Println("TargetProjectRoot:", targetProjectRoot)
	fmt.Printf("Backing up %d files, %s\n", len(selected), formatBytes(sumSize(selected)))

	stats := backupFiles(selected, targetProjectRoot, dryRun)

	if dryRun {
		fmt.Printf("Result (dry-run): would_copy=%d skipped=%d failed=%d\n", stats.WouldCopy, stats.Skipped, stats.Failed)
	} else {
		fmt.Printf("Result: copied=%d skipped=%d failed=%d\n", stats.Copied, stats.Skipped, stats.Failed)
	}

	if stats.Failed > 0 {
		fmt.Println("Failed list:")
		for _, line := range stats.FailList {
			fmt.Println("-", line)
		}
		os.Exit(2)
	}
}

func promptSourcePath(currentSource string) (string, error) {
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "找不到 .gitignore（或不是 Git 儲存庫）：", currentSource)
	fmt.Fprint(os.Stderr, "請輸入來源目錄路徑：")

	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimSpace(line)
	line = strings.Trim(line, "\"")
	if line == "" {
		return "", errors.New("empty source")
	}
	return line, nil
}

func (m model) Init() tea.Cmd {
	return nil
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil
	case tea.KeyMsg:
		switch m.st {
		case stateSelect:
			return m.updateSelect(msg)
		case stateTarget:
			return m.updateTarget(msg)
		case stateConfirm:
			return m.updateConfirm(msg)
		case stateDone:
			return m, tea.Quit
		}
	}

	return m, nil
}

func (m model) View() string {
	var b strings.Builder

	switch m.st {
	case stateSelect:
		b.WriteString("選擇要備份的項目（↑/↓、Space、Enter；Ctrl+A 全選／Ctrl+N 全不選；Ctrl+Q 離開）\n")
		b.WriteString("篩選：")
		if m.filter == "" {
			b.WriteString("(輸入文字以篩選，ESC 清除)")
		} else {
			b.WriteString(m.filter)
		}
		b.WriteString("\n")
		b.WriteString(fmt.Sprintf("已選取：%d 個檔案（%s）\n\n", m.selCount, formatBytes(m.selSize)))

		if len(m.filtered) == 0 {
			b.WriteString("(沒有符合篩選的項目)\n")
			return b.String()
		}

		visible := m.visibleIndices()
		for _, idx := range visible {
			cur := " "
			if idx == m.filtered[m.cursor] {
				cur = ">"
			}
			e := m.entries[idx]
			mark := "[ ]"
			if e.Selected {
				mark = "[*]"
			}
			b.WriteString(fmt.Sprintf("%s %s %s\n", cur, mark, e.Display))
		}
		return b.String()

	case stateTarget:
		b.WriteString("步驟 3/4：輸入目標路徑\n")
		b.WriteString("目標：")
		b.WriteString(m.target)
		b.WriteString("\n(Enter 確認，ESC 返回)\n")
		return b.String()

	case stateConfirm:
		selected := expandSelected(m.entries, m.groupMap, m.itemMap)
		b.WriteString("步驟 4/4：確認\n")
		b.WriteString(fmt.Sprintf("已選取：%d 個檔案（%s）\n", len(selected), formatBytes(sumSize(selected))))
		b.WriteString("目標：")
		b.WriteString(m.target)
		b.WriteString("\n確定執行？(Y/N)\n")
		if m.message != "" {
			b.WriteString(m.message)
			b.WriteString("\n")
		}
		return b.String()
	}

	return b.String()
}

func (m model) updateSelect(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.cancel()
	case tea.KeyCtrlA:
		for i := range m.entries {
			m.entries[i].Selected = true
		}
		m.selCount, m.selSize = selectedSummary(m.entries)
		return m, nil
	case tea.KeyCtrlN:
		for i := range m.entries {
			m.entries[i].Selected = false
		}
		m.selCount, m.selSize = 0, 0
		return m, nil
	case tea.KeyCtrlQ:
		return m.cancel()
	case tea.KeyEsc:
		if m.filter != "" {
			m.filter = ""
			m.rebuildFilter()
		}
	case tea.KeyUp:
		if m.cursor > 0 {
			m.cursor--
		}
	case tea.KeyDown:
		if m.cursor < len(m.filtered)-1 {
			m.cursor++
		}
	case tea.KeyEnter:
		if m.selCount == 0 {
			m.message = "尚未選取任何項目"
			return m, nil
		}
		if strings.TrimSpace(m.target) != "" {
			m.st = stateConfirm
			return m, nil
		}
		m.st = stateTarget
		return m, nil
	case tea.KeyRunes:
		r := msg.Runes
		if len(r) > 0 {
			// Some terminals (notably on Windows) send Space as KeyRunes rather than KeySpace.
			if len(r) == 1 && r[0] == ' ' {
				if len(m.filtered) == 0 {
					return m, nil
				}
				idx := m.filtered[m.cursor]
				m.toggleEntry(idx)
				return m, nil
			}
			m.filter += string(r)
			m.rebuildFilter()
		}
	case tea.KeySpace:
		if len(m.filtered) == 0 {
			return m, nil
		}
		idx := m.filtered[m.cursor]
		m.toggleEntry(idx)
	case tea.KeyBackspace, tea.KeyDelete:
		if len(m.filter) > 0 {
			m.filter = m.filter[:len(m.filter)-1]
			m.rebuildFilter()
		}
	}

	return m, nil
}

func (m model) updateTarget(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.cancel()
	case tea.KeyEsc:
		m.st = stateSelect
	case tea.KeyEnter:
		if strings.TrimSpace(m.target) == "" {
			m.message = "目標路徑必填"
			return m, nil
		}
		m.st = stateConfirm
	case tea.KeyBackspace, tea.KeyDelete:
		if len(m.target) > 0 {
			m.target = m.target[:len(m.target)-1]
		}
	case tea.KeyRunes:
		m.target += string(msg.Runes)
	}
	return m, nil
}

func (m model) updateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.cancel()
	case tea.KeyRunes:
		if len(msg.Runes) == 0 {
			return m, nil
		}
		r := msg.Runes[0]
		if r == 'y' || r == 'Y' {
			m.confirmed = true
			return m, tea.Quit
		}
		if r == 'n' || r == 'N' {
			return m.cancel()
		}
	}
	return m, nil
}

func (m model) cancel() (tea.Model, tea.Cmd) {
	m.confirmed = false
	return m, tea.Quit
}

func (m *model) rebuildFilter() {
	m.filtered = m.filtered[:0]
	needle := strings.ToLower(strings.TrimSpace(m.filter))
	for i, e := range m.entries {
		if needle == "" || strings.Contains(strings.ToLower(e.Display), needle) {
			m.filtered = append(m.filtered, i)
		}
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = max(0, len(m.filtered)-1)
	}
}

func (m model) visibleIndices() []int {
	if len(m.filtered) == 0 {
		return nil
	}
	maxLines := 15
	if m.height > 6 {
		maxLines = m.height - 6
	}
	start := m.cursor - maxLines/2
	if start < 0 {
		start = 0
	}
	end := start + maxLines
	if end > len(m.filtered) {
		end = len(m.filtered)
		start = max(0, end-maxLines)
	}
	res := make([]int, 0, end-start)
	for _, idx := range m.filtered[start:end] {
		res = append(res, idx)
	}
	return res
}

func buildSelectionPlan(items []ignoredItem) selectionPlan {
	bulkyNames := map[string]struct{}{
		"node_modules": {},
		".vs":          {},
		"bin":          {},
		"obj":          {},
		"dist":         {},
		"build":        {},
		".next":        {},
		".nuxt":        {},
		".cache":       {},
		"coverage":     {},
	}

	bulkyGroupCandidates := map[string][]ignoredItem{}
	ruleGroupCandidates := map[string][]ignoredItem{}
	for _, it := range items {
		if key := groupKey(it.RelPath, bulkyNames); key != "" {
			bulkyGroupCandidates[key] = append(bulkyGroupCandidates[key], it)
		}
		if it.RuleDir != "" {
			ruleGroupCandidates[it.RuleDir] = append(ruleGroupCandidates[it.RuleDir], it)
		}
	}

	minBulkyGroupCount := 20
	entries := make([]entry, 0, len(items))
	groupMap := map[string][]ignoredItem{}
	itemMap := map[string]ignoredItem{}
	grouped := map[string]struct{}{}

	for key, list := range bulkyGroupCandidates {
		if len(list) < minBulkyGroupCount {
			continue
		}
		grouped[key] = struct{}{}
		groupMap[key] = list
		size := sumSize(list)
		selected := true
		if _, ok := bulkyNames[filepath.Base(key)]; ok {
			selected = false
		}
		entries = append(entries, entry{
			Kind:     "group",
			Key:      key,
			Display:  fmt.Sprintf("%s/* (%d files, %s)", key, len(list), formatBytes(size)),
			Count:    len(list),
			Size:     size,
			Selected: selected,
		})
	}

	for key, list := range ruleGroupCandidates {
		if _, ok := grouped[key]; ok {
			continue
		}
		if len(list) == 0 {
			continue
		}
		grouped[key] = struct{}{}
		groupMap[key] = list
		size := sumSize(list)
		selected := true
		if _, ok := bulkyNames[filepath.Base(key)]; ok {
			selected = false
		}
		entries = append(entries, entry{
			Kind:     "group",
			Key:      key,
			Display:  fmt.Sprintf("%s/* (%d files, %s)", key, len(list), formatBytes(size)),
			Count:    len(list),
			Size:     size,
			Selected: selected,
		})
	}

	for _, it := range items {
		bulkyKey := groupKey(it.RelPath, bulkyNames)
		if bulkyKey != "" {
			if _, ok := grouped[bulkyKey]; ok {
				continue
			}
		}
		if it.RuleDir != "" {
			if _, ok := grouped[it.RuleDir]; ok {
				continue
			}
		}
		if isUnderAnyGroup(it.RelPath, grouped) {
			continue
		}

		selected := true
		if bulkyKey != "" {
			if _, ok := bulkyNames[filepath.Base(bulkyKey)]; ok {
				selected = false
			}
		}
		if !defaultSelectForFile(it.RelPath) {
			selected = false
		}
		entries = append(entries, entry{
			Kind:     "file",
			Key:      it.RelPath,
			Display:  it.RelPath,
			Count:    1,
			Size:     it.Size,
			Selected: selected,
		})
		itemMap[it.RelPath] = it
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Display < entries[j].Display })
	return selectionPlan{Entries: entries, GroupMap: groupMap, ItemMap: itemMap}
}

func groupKey(rel string, bulky map[string]struct{}) string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := 0; i < len(parts); i++ {
		if _, ok := bulky[parts[i]]; ok {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}

func isUnderAnyGroup(rel string, grouped map[string]struct{}) bool {
	rel = filepath.ToSlash(rel)
	lowerRel := strings.ToLower(rel)
	for key := range grouped {
		k := filepath.ToSlash(key)
		if k == "" {
			continue
		}
		kLower := strings.ToLower(k)
		if strings.HasPrefix(lowerRel, kLower+"/") {
			return true
		}
	}
	return false
}

func defaultSelectForFile(rel string) bool {
	p := strings.ToLower(filepath.ToSlash(rel))
	if strings.HasSuffix(p, ".user") ||
		strings.HasSuffix(p, ".suo") ||
		strings.HasSuffix(p, ".rsuser") ||
		strings.HasSuffix(p, ".userosscache") {
		return false
	}
	// Publish profiles may include machine/user specific or secret values.
	if strings.Contains(p, "/properties/publishprofiles/") && strings.HasSuffix(p, ".pubxml") {
		return false
	}
	return true
}

func selectedSummary(entries []entry) (count int, size int64) {
	for _, e := range entries {
		if !e.Selected {
			continue
		}
		count += e.Count
		size += e.Size
	}
	return count, size
}

func (m *model) toggleEntry(idx int) {
	e := &m.entries[idx]
	if e.Selected {
		e.Selected = false
		m.selCount -= e.Count
		m.selSize -= e.Size
		return
	}
	e.Selected = true
	m.selCount += e.Count
	m.selSize += e.Size
}

func expandSelected(entries []entry, groupMap map[string][]ignoredItem, itemMap map[string]ignoredItem) []ignoredItem {
	res := make([]ignoredItem, 0)
	for _, e := range entries {
		if !e.Selected {
			continue
		}
		if e.Kind == "group" {
			res = append(res, groupMap[e.Key]...)
		} else {
			if it, ok := itemMap[e.Key]; ok {
				res = append(res, it)
			}
		}
	}
	return res
}

func buildIgnoredItems(sourceAbs, repoRoot string, ignoredGitRel []string, ignoredRules map[string]ignoreRule) []ignoredItem {
	items := make([]ignoredItem, 0)

	relFromRepo, err := filepath.Rel(repoRoot, sourceAbs)
	if err != nil {
		relFromRepo = "."
	}
	relFromRepo = filepath.ToSlash(relFromRepo)
	if relFromRepo == "." {
		relFromRepo = ""
	}

	for _, gitRel := range ignoredGitRel {
		gitRel = filepath.ToSlash(gitRel)

		relToSource, ok := relPathToSource(gitRel, relFromRepo)
		if !ok || strings.TrimSpace(relToSource) == "" {
			continue
		}

		srcFile := filepath.Join(sourceAbs, filepath.FromSlash(relToSource))
		info, err := os.Stat(srcFile)
		if err != nil || info.IsDir() {
			continue
		}

		ruleDir := ""
		if r, ok := ignoredRules[gitRel]; ok {
			ruleDirRepo := ruleDirForPath(gitRel, r)
			if ruleDirRepo != "" {
				if rd, ok := relPathToSource(ruleDirRepo, relFromRepo); ok && strings.TrimSpace(rd) != "" {
					ruleDir = rd
				}
			}
		}

		items = append(items, ignoredItem{
			RelPath: relToSource,
			SrcPath: srcFile,
			RuleDir: ruleDir,
			Size:    info.Size(),
			ModTime: info.ModTime(),
		})
	}

	return items
}

func relPathToSource(gitRel, sourceRel string) (string, bool) {
	if sourceRel == "" {
		return gitRel, true
	}
	if gitRel == sourceRel {
		return "", false
	}
	prefix := sourceRel + "/"
	if strings.HasPrefix(strings.ToLower(gitRel), strings.ToLower(prefix)) {
		return gitRel[len(prefix):], true
	}
	return "", false
}

func findGitignoreFiles(repoRoot, sourceAbs string) []string {
	res := make([]string, 0)
	_ = filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.EqualFold(d.Name(), ".gitignore") {
			if withinSource(path, sourceAbs) {
				res = append(res, path)
			}
		}
		return nil
	})
	sort.Strings(res)
	return res
}

func withinSource(path, sourceAbs string) bool {
	path = filepath.Clean(path)
	sourceAbs = filepath.Clean(sourceAbs)
	if strings.HasPrefix(strings.ToLower(path), strings.ToLower(sourceAbs+string(os.PathSeparator))) {
		return true
	}
	if strings.HasPrefix(strings.ToLower(sourceAbs), strings.ToLower(filepath.Dir(path)+string(os.PathSeparator))) {
		return true
	}
	return false
}

func gitTopLevel(sourceAbs string) (string, error) {
	out, err := runGit([]string{"-C", sourceAbs, "rev-parse", "--show-toplevel"}, false)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

type ignoreRule struct {
	Source  string
	Pattern string
}

func gitIgnored(repoRoot string) ([]string, map[string]ignoreRule, error) {
	b, err := runGitBytes([]string{"-C", repoRoot, "ls-files", "-o", "-i", "--exclude-standard", "-z"})
	if err != nil {
		return nil, nil, err
	}
	paths := parseNullList(b)
	if len(paths) == 0 {
		return nil, map[string]ignoreRule{}, nil
	}

	rules, err := gitCheckIgnoreRules(repoRoot, paths)
	if err != nil {
		return paths, map[string]ignoreRule{}, nil
	}
	return paths, rules, nil
}

func gitCheckIgnoreRules(repoRoot string, gitRelPaths []string) (map[string]ignoreRule, error) {
	var in strings.Builder
	for _, p := range gitRelPaths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		in.WriteString(filepath.ToSlash(p))
		in.WriteByte('\n')
	}

	cmd := exec.Command("git", "-C", repoRoot, "check-ignore", "-v", "--stdin")
	cmd.Stdin = strings.NewReader(in.String())
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		if errBuf.Len() > 0 {
			return nil, errors.New(errBuf.String())
		}
		return nil, err
	}

	rules := map[string]ignoreRule{}
	s := bufio.NewScanner(bytes.NewReader(out.Bytes()))
	for s.Scan() {
		line := s.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		left, p := parts[0], filepath.ToSlash(strings.TrimSpace(parts[1]))
		// left format: source:linenum:pattern
		i := strings.LastIndex(left, ":")
		if i < 0 {
			continue
		}
		left2, pattern := left[:i], left[i+1:]
		j := strings.LastIndex(left2, ":")
		if j < 0 {
			continue
		}
		source := filepath.ToSlash(left2[:j])
		if abs := filepath.FromSlash(source); filepath.IsAbs(abs) {
			if rel, err := filepath.Rel(repoRoot, abs); err == nil {
				source = filepath.ToSlash(rel)
			}
		}
		rules[p] = ignoreRule{Source: source, Pattern: pattern}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return rules, nil
}

func extractDirPattern(pattern string) (dir string, rooted bool, ok bool) {
	p := strings.TrimSpace(pattern)
	if p == "" || strings.HasPrefix(p, "!") {
		return "", false, false
	}
	rooted = strings.HasPrefix(p, "/")
	p = strings.TrimPrefix(p, "/")
	p = filepath.ToSlash(p)

	switch {
	case strings.HasSuffix(p, "/**"):
		p = strings.TrimSuffix(p, "/**")
	case strings.HasSuffix(p, "/*"):
		p = strings.TrimSuffix(p, "/*")
	case strings.HasSuffix(p, "/"):
		p = strings.TrimSuffix(p, "/")
	default:
		return "", rooted, false
	}

	if p == "" {
		return "", rooted, false
	}
	if strings.ContainsAny(p, "*?[") {
		return "", rooted, false
	}
	return p, rooted, true
}

func ruleDirForPath(gitRel string, r ignoreRule) string {
	dirPat, rooted, ok := extractDirPattern(r.Pattern)
	if !ok {
		return ""
	}

	base := dirPat
	if !rooted {
		src := filepath.ToSlash(r.Source)
		if src != "" && !strings.HasPrefix(src, ".git/") {
			srcDir := path.Dir(src)
			if srcDir != "." {
				base = path.Join(srcDir, dirPat)
			}
		}
	}
	base = strings.TrimPrefix(filepath.ToSlash(base), "/")

	gitRel = filepath.ToSlash(gitRel)
	if strings.HasPrefix(strings.ToLower(gitRel), strings.ToLower(base+"/")) {
		return base
	}
	return ""
}

func runGit(args []string, wantStderr bool) (string, error) {
	cmd := exec.Command("git", args...)
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		if wantStderr {
			return "", errors.New(errBuf.String())
		}
		return "", err
	}
	return out.String(), nil
}

func runGitBytes(args []string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		if errBuf.Len() > 0 {
			return nil, errors.New(errBuf.String())
		}
		return nil, err
	}
	return out.Bytes(), nil
}

func parseNullList(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	parts := bytes.Split(b, []byte{0})
	res := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		res = append(res, string(p))
	}
	return res
}

type backupStats struct {
	Copied    int
	Skipped   int
	WouldCopy int
	Failed    int
	FailList  []string
}

func backupFiles(items []ignoredItem, targetProjectRoot string, dryRun bool) backupStats {
	stats := backupStats{FailList: make([]string, 0)}

	if !dryRun {
		if err := os.MkdirAll(targetProjectRoot, 0755); err != nil {
			stats.Failed++
			stats.FailList = append(stats.FailList, err.Error())
			return stats
		}
	}

	total := len(items)
	for i, it := range items {
		dst := filepath.Join(targetProjectRoot, filepath.FromSlash(it.RelPath))
		percent := int(float64(i) / float64(max(1, total)) * 100)
		fmt.Printf("\r[%3d%%] %d/%d %s", percent, i+1, total, it.RelPath)

		result, err := copyFileIfNeeded(it.SrcPath, dst, it.ModTime, dryRun)
		if err != nil {
			stats.Failed++
			stats.FailList = append(stats.FailList, fmt.Sprintf("%s -> %v", it.RelPath, err))
			continue
		}
		switch result {
		case "copied":
			stats.Copied++
		case "skipped":
			stats.Skipped++
		case "would_copy":
			stats.WouldCopy++
		}
	}
	fmt.Println("")
	return stats
}

func copyFileIfNeeded(src, dst string, srcMod time.Time, dryRun bool) (string, error) {
	if src == "" {
		return "", errors.New("missing source path")
	}

	srcInfo, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if srcInfo.IsDir() {
		return "skipped", nil
	}

	if dstInfo, err := os.Stat(dst); err == nil {
		if dstInfo.Size() == srcInfo.Size() && !srcMod.After(dstInfo.ModTime()) {
			return "skipped", nil
		}
	}

	if dryRun {
		return "would_copy", nil
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return "", err
	}

	const maxRetries = 3
	for i := 0; i < maxRetries; i++ {
		if err := copyOnce(src, dst, srcInfo, srcMod); err != nil {
			if i == maxRetries-1 {
				return "", err
			}
			time.Sleep(time.Duration((i+1)*200) * time.Millisecond)
			continue
		}
		return "copied", nil
	}

	return "", errors.New("copy failed")
}

func copyOnce(src, dst string, srcInfo os.FileInfo, srcMod time.Time) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}

	if err := out.Close(); err != nil {
		return err
	}

	if err := os.Chtimes(dst, time.Now(), srcMod); err != nil {
		return err
	}

	if err := os.Chmod(dst, srcInfo.Mode()); err != nil {
		return err
	}

	return nil
}

func sumSize(items []ignoredItem) int64 {
	var total int64
	for _, it := range items {
		total += it.Size
	}
	return total
}

func formatBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v := float64(n)
	idx := 0
	for v >= 1024 && idx < len(units)-1 {
		v /= 1024
		idx++
	}
	return fmt.Sprintf("%.2f %s", v, units[idx])
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

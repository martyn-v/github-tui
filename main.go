package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type config struct {
	Token          string   `json:"token"`
	Repos          []string `json:"repos"`
	RefreshSeconds int      `json:"refresh_seconds"`
}

type PR struct {
	Title     string `json:"title"`
	Number    int    `json:"number"`
	HTMLURL   string `json:"html_url"`
	User      user   `json:"user"`
	CreatedAt string `json:"created_at"`
	Draft     bool   `json:"draft"`
	Head      head   `json:"head"`
	Repo      string // populated after fetch
}

type user struct {
	Login string `json:"login"`
}

type head struct {
	SHA string `json:"sha"`
	Ref string `json:"ref"`
}

type CheckRun struct {
	Name       string
	Status     string // queued, in_progress, completed
	Conclusion string // success, failure, neutral, cancelled, skipped, timed_out, action_required
}

type model struct {
	prs           []PR
	cursor        int
	loading       bool
	err           error
	width         int
	height        int
	cfg           config
	detailView    bool
	checks        []CheckRun
	detailLoading bool
	detailErr     error
}

type prsMsg []PR
type errMsg error
type tickMsg time.Time
type checksMsg []CheckRun
type checksErrMsg error

func tickCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func fetchPRs(cfg config) tea.Cmd {
	return func() tea.Msg {
		var allPRs []PR
		client := &http.Client{Timeout: 10 * time.Second}

		for _, repo := range cfg.Repos {
			url := fmt.Sprintf("https://api.github.com/repos/%s/pulls?state=open&per_page=100", repo)
			req, err := http.NewRequest("GET", url, nil)
			if err != nil {
				return errMsg(err)
			}
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			req.Header.Set("Accept", "application/vnd.github+json")

			resp, err := client.Do(req)
			if err != nil {
				return errMsg(err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != 200 {
				return errMsg(fmt.Errorf("GitHub API returned %d for %s", resp.StatusCode, repo))
			}

			var prs []PR
			if err := json.NewDecoder(resp.Body).Decode(&prs); err != nil {
				return errMsg(err)
			}
			for i := range prs {
				prs[i].Repo = repo
			}
			allPRs = append(allPRs, prs...)
		}
		sort.Slice(allPRs, func(i, j int) bool {
			return allPRs[i].CreatedAt > allPRs[j].CreatedAt
		})
		return prsMsg(allPRs)
	}
}

func fetchChecks(cfg config, repo, sha, branch string) tea.Cmd {
	return func() tea.Msg {
		client := &http.Client{Timeout: 10 * time.Second}
		var allChecks []CheckRun

		// Fetch workflow runs for this branch's HEAD commit via Actions API
		// (works with fine-grained PATs that have Actions read permission)
		wrURL := fmt.Sprintf("https://api.github.com/repos/%s/actions/runs?head_sha=%s&per_page=100", repo, sha)
		req, err := http.NewRequest("GET", wrURL, nil)
		if err != nil {
			return checksErrMsg(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set("Accept", "application/vnd.github+json")

		resp, err := client.Do(req)
		if err != nil {
			return checksErrMsg(err)
		}
		defer resp.Body.Close()

		if resp.StatusCode == 200 {
			var wrResp struct {
				WorkflowRuns []struct {
					Name       string  `json:"name"`
					Status     string  `json:"status"`      // queued, in_progress, completed
					Conclusion *string `json:"conclusion"`   // success, failure, cancelled, etc. (null if not completed)
				} `json:"workflow_runs"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&wrResp); err == nil {
				for _, wr := range wrResp.WorkflowRuns {
					conclusion := ""
					if wr.Conclusion != nil {
						conclusion = *wr.Conclusion
					}
					allChecks = append(allChecks, CheckRun{
						Name:       wr.Name,
						Status:     wr.Status,
						Conclusion: conclusion,
					})
				}
			}
		}

		// Also try workflow jobs for more granular detail
		if len(allChecks) > 0 {
			// Fetch jobs for each workflow run to get individual step-level checks
			jURL := fmt.Sprintf("https://api.github.com/repos/%s/actions/runs?head_sha=%s&per_page=100", repo, sha)
			req2, err := http.NewRequest("GET", jURL, nil)
			if err == nil {
				req2.Header.Set("Authorization", "Bearer "+cfg.Token)
				req2.Header.Set("Accept", "application/vnd.github+json")
				resp2, err := client.Do(req2)
				if err == nil {
					defer resp2.Body.Close()
					if resp2.StatusCode == 200 {
						var runsResp struct {
							WorkflowRuns []struct {
								ID   int64  `json:"id"`
								Name string `json:"name"`
							} `json:"workflow_runs"`
						}
						if json.NewDecoder(resp2.Body).Decode(&runsResp) == nil {
							// Replace top-level workflow entries with individual jobs
							allChecks = nil
							for _, run := range runsResp.WorkflowRuns {
								jobsURL := fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d/jobs?per_page=100", repo, run.ID)
								reqJ, err := http.NewRequest("GET", jobsURL, nil)
								if err != nil {
									continue
								}
								reqJ.Header.Set("Authorization", "Bearer "+cfg.Token)
								reqJ.Header.Set("Accept", "application/vnd.github+json")
								respJ, err := client.Do(reqJ)
								if err != nil {
									continue
								}
								defer respJ.Body.Close()
								if respJ.StatusCode == 200 {
									var jobsResp struct {
										Jobs []struct {
											Name       string  `json:"name"`
											Status     string  `json:"status"`
											Conclusion *string `json:"conclusion"`
										} `json:"jobs"`
									}
									if json.NewDecoder(respJ.Body).Decode(&jobsResp) == nil {
										for _, job := range jobsResp.Jobs {
											conclusion := ""
											if job.Conclusion != nil {
												conclusion = *job.Conclusion
											}
											allChecks = append(allChecks, CheckRun{
												Name:       run.Name + " / " + job.Name,
												Status:     job.Status,
												Conclusion: conclusion,
											})
										}
									}
								}
							}
						}
					}
				}
			}
		}

		// Also fetch commit statuses (older CI integrations like external services)
		csURL := fmt.Sprintf("https://api.github.com/repos/%s/commits/%s/status", repo, sha)
		reqS, err := http.NewRequest("GET", csURL, nil)
		if err == nil {
			reqS.Header.Set("Authorization", "Bearer "+cfg.Token)
			reqS.Header.Set("Accept", "application/vnd.github+json")
			respS, err := client.Do(reqS)
			if err == nil {
				defer respS.Body.Close()
				if respS.StatusCode == 200 {
					var csResp struct {
						Statuses []struct {
							Context string `json:"context"`
							State   string `json:"state"`
						} `json:"statuses"`
					}
					if json.NewDecoder(respS.Body).Decode(&csResp) == nil {
						for _, s := range csResp.Statuses {
							conclusion := s.State
							status := "completed"
							if s.State == "pending" {
								status = "in_progress"
								conclusion = ""
							}
							allChecks = append(allChecks, CheckRun{
								Name:       s.Context,
								Status:     status,
								Conclusion: conclusion,
							})
						}
					}
				}
			}
		}

		return checksMsg(allChecks)
	}
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	}
	if cmd != nil {
		_ = cmd.Start()
	}
}

func initialModel(cfg config) model {
	return model{
		loading: true,
		cfg:     cfg,
	}
}

func (m model) refreshDuration() time.Duration {
	if m.cfg.RefreshSeconds > 0 {
		return time.Duration(m.cfg.RefreshSeconds) * time.Second
	}
	return 0
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{fetchPRs(m.cfg)}
	if d := m.refreshDuration(); d > 0 {
		cmds = append(cmds, tickCmd(d))
	}
	return tea.Batch(cmds...)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

	case tea.KeyMsg:
		if m.detailView {
			return m.updateDetail(msg)
		}
		return m.updateList(msg)

	case tickMsg:
		if !m.detailView {
			m.loading = true
			m.err = nil
			return m, fetchPRs(m.cfg)
		}
		// Skip auto-refresh while in detail view, reschedule
		if d := m.refreshDuration(); d > 0 {
			return m, tickCmd(d)
		}

	case prsMsg:
		m.prs = msg
		m.loading = false
		if d := m.refreshDuration(); d > 0 {
			return m, tickCmd(d)
		}

	case errMsg:
		m.err = msg
		m.loading = false
		if d := m.refreshDuration(); d > 0 {
			return m, tickCmd(d)
		}

	case checksMsg:
		m.checks = msg
		m.detailLoading = false

	case checksErrMsg:
		m.detailErr = msg
		m.detailLoading = false
	}

	return m, nil
}

func (m model) updateList(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.prs)-1 {
			m.cursor++
		}
	case "enter":
		if len(m.prs) > 0 {
			pr := m.prs[m.cursor]
			m.detailView = true
			m.detailLoading = true
			m.detailErr = nil
			m.checks = nil
			return m, fetchChecks(m.cfg, pr.Repo, pr.Head.SHA, pr.Head.Ref)
		}
	case "o":
		if len(m.prs) > 0 {
			openBrowser(m.prs[m.cursor].HTMLURL)
		}
	case "r":
		m.loading = true
		m.err = nil
		return m, fetchPRs(m.cfg)
	}
	return m, nil
}

func (m model) updateDetail(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "esc", "backspace":
		m.detailView = false
		m.checks = nil
		m.detailErr = nil
	case "o":
		if len(m.prs) > 0 {
			openBrowser(m.prs[m.cursor].HTMLURL)
		}
	case "r":
		if len(m.prs) > 0 {
			pr := m.prs[m.cursor]
			m.detailLoading = true
			m.detailErr = nil
			m.checks = nil
			return m, fetchChecks(m.cfg, pr.Repo, pr.Head.SHA, pr.Head.Ref)
		}
	}
	return m, nil
}

// Styles

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#ffffff")).
			Background(lipgloss.Color("#6e40c9")).
			Padding(0, 1)

	selectedStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#ffffff")).
			Background(lipgloss.Color("#30363d"))

	repoStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#8b949e"))

	numberStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#58a6ff"))

	authorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#d2a8ff"))

	draftStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#8b949e")).
			Italic(true)

	helpStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#484f58"))

	errStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#f85149"))

	successStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#3fb950"))

	failureStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#f85149"))

	pendingStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#d29922"))

	neutralStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#8b949e"))

	checkNameStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#c9d1d9"))

	detailHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#c9d1d9"))
)

func checkIcon(cr CheckRun) string {
	if cr.Status != "completed" {
		switch cr.Status {
		case "in_progress":
			return pendingStyle.Render("●")
		default:
			return neutralStyle.Render("○")
		}
	}
	switch cr.Conclusion {
	case "success":
		return successStyle.Render("✓")
	case "failure", "timed_out", "action_required":
		return failureStyle.Render("✗")
	case "cancelled":
		return failureStyle.Render("⊘")
	case "skipped", "neutral":
		return neutralStyle.Render("—")
	default:
		return neutralStyle.Render("?")
	}
}

func checkLabel(cr CheckRun) string {
	if cr.Status != "completed" {
		return pendingStyle.Render(cr.Status)
	}
	switch cr.Conclusion {
	case "success":
		return successStyle.Render(cr.Conclusion)
	case "failure", "timed_out", "action_required":
		return failureStyle.Render(cr.Conclusion)
	default:
		return neutralStyle.Render(cr.Conclusion)
	}
}

func (m model) View() string {
	if m.detailView {
		return m.viewDetail()
	}
	return m.viewList()
}

func (m model) viewList() string {
	var b strings.Builder

	b.WriteString(titleStyle.Render(" Open Pull Requests "))
	b.WriteString("\n\n")

	if m.loading {
		b.WriteString("  Loading PRs...")
		return b.String()
	}

	if m.err != nil {
		b.WriteString(errStyle.Render(fmt.Sprintf("  Error: %v", m.err)))
		b.WriteString("\n\n")
		b.WriteString(helpStyle.Render("  r: retry  q: quit"))
		return b.String()
	}

	if len(m.prs) == 0 {
		b.WriteString("  No open PRs found.\n\n")
		b.WriteString(helpStyle.Render("  r: refresh  q: quit"))
		return b.String()
	}

	// Determine how many items we can show
	maxVisible := m.height - 5 // reserve space for header + footer
	if maxVisible < 1 {
		maxVisible = 10
	}

	// Calculate scroll window
	start := 0
	if m.cursor >= maxVisible {
		start = m.cursor - maxVisible + 1
	}
	end := start + maxVisible
	if end > len(m.prs) {
		end = len(m.prs)
	}

	for i := start; i < end; i++ {
		pr := m.prs[i]
		cursor := "  "
		if i == m.cursor {
			cursor = "> "
		}

		repo := repoStyle.Render(pr.Repo)
		num := numberStyle.Render(fmt.Sprintf("#%d", pr.Number))
		author := authorStyle.Render("@" + pr.User.Login)

		title := pr.Title
		if pr.Draft {
			title = draftStyle.Render("[draft] ") + title
		}

		line := fmt.Sprintf("%s%s %s %s  %s", cursor, repo, num, title, author)

		if i == m.cursor {
			line = selectedStyle.Render(line)
		}

		b.WriteString(line)
		b.WriteString("\n")
	}

	b.WriteString("\n")
	count := fmt.Sprintf("  %d open PR(s) across %d repo(s)", len(m.prs), len(m.cfg.Repos))
	b.WriteString(helpStyle.Render(count))
	b.WriteString("\n")
	b.WriteString(helpStyle.Render("  j/k: navigate  enter: details  o: open in browser  r: refresh  q: quit"))

	return b.String()
}

func (m model) viewDetail() string {
	var b strings.Builder

	if m.cursor >= len(m.prs) {
		return "No PR selected"
	}
	pr := m.prs[m.cursor]

	// Header
	b.WriteString(titleStyle.Render(" PR Details "))
	b.WriteString("\n\n")

	b.WriteString(fmt.Sprintf("  %s %s %s  %s\n",
		repoStyle.Render(pr.Repo),
		numberStyle.Render(fmt.Sprintf("#%d", pr.Number)),
		detailHeaderStyle.Render(pr.Title),
		authorStyle.Render("@"+pr.User.Login),
	))

	if pr.Draft {
		b.WriteString(fmt.Sprintf("  %s\n", draftStyle.Render("Draft")))
	}
	b.WriteString("\n")

	// Checks
	b.WriteString(detailHeaderStyle.Render("  Checks"))
	b.WriteString("\n\n")

	if m.detailLoading {
		b.WriteString("  Loading checks...")
		b.WriteString("\n")
	} else if m.detailErr != nil {
		b.WriteString(errStyle.Render(fmt.Sprintf("  Error: %v", m.detailErr)))
		b.WriteString("\n")
	} else if len(m.checks) == 0 {
		b.WriteString(helpStyle.Render("  No checks found."))
		b.WriteString("\n")
	} else {
		// Summary counts
		var passed, failed, pending int
		for _, c := range m.checks {
			if c.Status != "completed" {
				pending++
			} else {
				switch c.Conclusion {
				case "success":
					passed++
				case "failure", "timed_out", "action_required", "cancelled":
					failed++
				}
			}
		}
		summary := fmt.Sprintf("  %s %d passed  %s %d failed  %s %d pending",
			successStyle.Render("✓"), passed,
			failureStyle.Render("✗"), failed,
			pendingStyle.Render("●"), pending,
		)
		b.WriteString(summary)
		b.WriteString("\n\n")

		for _, c := range m.checks {
			icon := checkIcon(c)
			name := checkNameStyle.Render(c.Name)
			label := checkLabel(c)
			b.WriteString(fmt.Sprintf("  %s %s  %s\n", icon, name, label))
		}
	}

	b.WriteString("\n")
	b.WriteString(helpStyle.Render("  esc: back  o: open in browser  r: refresh checks  q: quit"))

	return b.String()
}

func loadConfig() (config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return config{}, err
	}

	path := home + "/.config/github-tui/config.json"
	data, err := os.ReadFile(path)
	if err != nil {
		return config{}, fmt.Errorf("config not found at %s\n\nCreate it with:\n"+
			"mkdir -p ~/.config/github-tui && cat > ~/.config/github-tui/config.json <<EOF\n"+
			"{\n  \"token\": \"ghp_your_token\",\n  \"repos\": [\"owner/repo1\", \"owner/repo2\"]\n}\nEOF", path)
	}

	var cfg config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return config{}, fmt.Errorf("invalid config JSON: %w", err)
	}

	if cfg.Token == "" {
		return config{}, fmt.Errorf("token is required in config")
	}
	if len(cfg.Repos) == 0 {
		return config{}, fmt.Errorf("at least one repo is required in config")
	}

	return cfg, nil
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	p := tea.NewProgram(initialModel(cfg), tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

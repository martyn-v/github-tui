# github-tui

A terminal UI for viewing open pull requests and their CI check statuses across multiple GitHub repositories.

## Setup

### 1. Create a GitHub Personal Access Token

Create a **fine-grained PAT** at https://github.com/settings/personal-access-tokens/new with these repository permissions:

| Permission | Access |
|---|---|
| Actions | Read |
| Commit statuses | Read |
| Metadata | Read |
| Pull requests | Read |
| Workflows | Read & Write |

Scope the token to the repositories you want to monitor.

### 2. Create the config file

```sh
mkdir -p ~/.config/github-tui
```

Create `~/.config/github-tui/config.json`:

```json
{
  "token": "github_pat_...",
  "repos": [
    "owner/repo1",
    "owner/repo2"
  ],
  "refresh_seconds": 300
}
```

| Field | Required | Description |
|---|---|---|
| `token` | Yes | GitHub fine-grained PAT |
| `repos` | Yes | List of `owner/repo` to monitor |
| `refresh_seconds` | No | Auto-refresh interval in seconds (0 or omit to disable) |

### 3. Build and install

```sh
go build -o github-tui .
cp github-tui /usr/local/bin/
```

## Usage

```sh
github-tui
```

### Keybindings

#### PR list

| Key | Action |
|---|---|
| `j` / `k` / arrows | Navigate |
| `Enter` | View PR checks |
| `o` | Open PR in browser |
| `r` | Refresh |
| `q` / `Ctrl+C` | Quit |

#### Detail view

| Key | Action |
|---|---|
| `Esc` / `Backspace` | Back to list |
| `o` | Open PR in browser |
| `r` | Refresh checks |
| `q` / `Ctrl+C` | Quit |

# English-SQL VS Code Extension

Provides full language support for `.esql` files in VS Code:

- **Syntax highlighting** — keywords, strings, numbers, comments, interpolation
- **IntelliSense** — hover docs, go-to-definition, completions via the built-in LSP
- **Inline errors** — red squiggles from `--check` results, shown as you type
- **Code snippets** — `setn`, `sett`, `task`, `foreach`, `match`, `trycatch`, `test`, and more
- **Run/Check commands** — Ctrl+Shift+R to run, Ctrl+Shift+K to check
- **Format on save** — backed by `english-sql fmt`
- **REPL** — open an interactive session from the command palette

---

## Requirements

The `english-sql` executable must be on your PATH (or configured via `esql.executablePath`).

```bash
# Build and install:
cd english-sql
go build -o english-sql ./cmd
# Windows: copy english-sql.exe to somewhere on PATH
```

---

## Settings

| Setting | Default | Description |
|---|---|---|
| `esql.executablePath` | `english-sql` | Path to the compiler executable |
| `esql.mode` | `default` | `beginner` / `strict` / `advanced` |
| `esql.target` | `c` | Compilation target |
| `esql.optLevel` | `2` | Optimization level 0–3 |
| `esql.lsp.enable` | `true` | Enable LSP diagnostics |
| `esql.lsp.trace` | `off` | LSP trace level |

---

## Commands (Command Palette: `Ctrl+Shift+P`)

| Command | Shortcut |
|---|---|
| English-SQL: Run File | `Ctrl+Shift+R` |
| English-SQL: Check File | `Ctrl+Shift+K` |
| English-SQL: Format File | — |
| English-SQL: Show AST | — |
| English-SQL: Open REPL | — |

---

## Packaging the Extension

```bash
cd vscode-esql
npm install
npx vsce package          # produces esql-0.1.0.vsix
code --install-extension esql-0.1.0.vsix
```

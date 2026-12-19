{{if eq .Language "日本語"}}<persona-context kind="context" title="プロジェクト · {{attr .Name}} · 背景" url="">
作業ディレクトリから、このタスクはこのプロジェクトに属します。まず背景を確認してください。以下は同じプロジェクトの過去のタスクが完了したときの記録です。作業を続ける際はその内容に従い、同じ問題を避けてください。
{{with .OneLine}}
プロジェクト：{{.}}
{{end}}{{with .Note}}
プロジェクトメモ / 継続的な制約・例外ルール：
{{ctx .}}{{if $.NoteTruncated}}
（省略されました——全文は `kb_get` で参照してください）{{end}}
詳細やプロジェクト横断のルールは `kb_get` / `kb_search`（`projects`・`topics`・`docs`）で読み取り専用に参照できます。
{{end}}{{if .Outcomes}}
最近完了したタスク（新しい順）：
{{range .Outcomes}}- {{.When}} 「{{.Title}}」{{.Text}}
{{end}}{{end}}{{range .Extensions}}
拡張機能「{{ctx .Name}}」がまとめたプロジェクトの背景：
{{ctx .Text}}
{{end}}</persona-context>{{else if .Language}}<persona-context kind="context" title="Project · {{attr .Name}} · Background" url="">
This task belongs to this project, based on your working directory. Read the background first. These outcomes were recorded when earlier tasks in this project finished. Follow them and avoid the same pitfalls.
{{with .OneLine}}
Project: {{.}}
{{end}}{{with .Note}}
Project Notes / Visual Overrides & Standing Constraints:
{{ctx .}}{{if $.NoteTruncated}}
(truncated — use `kb_get` to read the full project note){{end}}
For full details or cross-project rules, query the knowledge base read-only via `kb_get` / `kb_search` (`projects`, `topics`, `docs`).
{{end}}{{if .Outcomes}}
Recent finished tasks (newest first):
{{range .Outcomes}}- {{.When}} “{{.Title}}” {{.Text}}
{{end}}{{end}}{{range .Extensions}}
Project background from extension “{{ctx .Name}}”:
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="项目 · {{attr .Name}} · 背景" url="">
这件事属于这个项目（按你的工作目录找到的）。先看背景；下面的结论是之前同项目的任务做完时记下的，接着做的时候照着来，别再踩同样的坑。
{{with .OneLine}}
项目：{{.}}
{{end}}{{with .Note}}
项目备注 / 视觉例外账本与长期约束：
{{ctx .}}{{if $.NoteTruncated}}
（已截断——完整内容请用 `kb_get` 只读查询该项目）{{end}}
完整或跨项目规则可通过 `kb_get` / `kb_search` 只读查询知识库（支持 `projects`、`topics`、`docs`）。
{{end}}{{if .Outcomes}}
最近几件做完的事（新的在前）：
{{range .Outcomes}}- {{.When}} 「{{.Title}}」{{.Text}}
{{end}}{{end}}{{range .Extensions}}
扩展「{{ctx .Name}}」为这个项目整理的背景：
{{ctx .Text}}
{{end}}</persona-context>{{end}}

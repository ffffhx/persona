🔔 {{if .Direction}}「{{.Direction}}」· {{end}}任务「{{.Title}}」{{if eq .Outcome "cannot"}}无法完成{{else}}已完成{{end}}{{if .Reason}}
结论：{{.Reason}}{{end}}{{if .Link}}
链接：{{.Link}}{{end}}{{if .TaskLink}}
任务：{{.TaskLink}}{{end}}
（这是 Persona 的任务结论回流，不是用户发的消息。{{if .AutoChecked}}Hub 已逐项核对通过并自动验收；{{else if .ByLeader}}主管{{if .Direction}}「{{.Direction}}」{{end}}已验收；{{else}}后台督办已验收；{{end}}用一两句话按「方向 · 任务名 · 结论」同步结果和链接给用户，不要抄卡片长文或验收标准清单，也不要再推通知。）

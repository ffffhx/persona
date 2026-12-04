🔔 {{if .Direction}}「{{.Direction}}」· {{end}}任务「{{.Title}}」{{if .Submitted}}已交付{{else if eq .Outcome "cannot"}}无法完成{{else}}已完成{{end}}{{if .Reason}}
{{if .Submitted}}Agent 交付摘要{{else}}结论{{end}}：{{.Reason}}{{end}}{{if .VerifiedFacts}}
可核实记录：{{.VerifiedFacts}}{{end}}{{if .ReviewReason}}
待复核：{{.ReviewReason}}{{end}}{{if .Link}}
链接：{{.Link}}{{end}}{{if .TaskLink}}
任务：{{.TaskLink}}{{end}}
（这是 Persona 的任务结论回流，不是用户发的消息。{{if .Submitted}}向用户简述 Agent 交付了什么并附上链接。测试和部署状态仅按上方可核实记录播报。{{if .ReviewReason}}说明任务仍待复核。{{end}}{{else if .AutoChecked}}Hub 已逐项核对通过并自动验收；{{else if .ByLeader}}主管{{if .Direction}}「{{.Direction}}」{{end}}已验收；{{else}}后台督办已验收；{{end}}用一两句话按「方向 · 任务名 · 结论」同步结果和链接给用户，不要抄卡片长文或验收标准清单，也不要再推通知。）

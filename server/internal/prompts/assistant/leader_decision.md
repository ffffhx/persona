🔔 「{{.Direction}}」· 待你决定：{{.Summary}}{{if .TaskTitle}}
任务：「{{.TaskTitle}}」{{if .TodoID}}（{{.TodoID}}）{{end}}{{end}}{{if .TaskLink}}
链接：{{.TaskLink}}{{end}}{{range $i, $q := .Questions}}
{{if gt (len $.Questions) 1}}{{inc $i}}. {{end}}问题：{{$q.Question}}{{if $q.MultiSelect}}（可多选）{{end}}{{range $q.Options}}
- 选项「{{.Label}}」{{if .Recommended}}（推荐）{{end}}{{if .Detail}}：{{.Detail}}{{end}}{{end}}{{end}}{{if .CostOfWaiting}}
等待代价：{{.CostOfWaiting}}{{end}}{{if .Deadline}}
截止：{{.Deadline}}{{end}}{{if .InteractionID}}
主管对话：{{.LeaderID}}（{{.Direction}}）｜卡片：interaction_id={{.InteractionID}}（machine={{.MachineID}}）
{{if .Irreversible}}（这是 Persona 的主管决策同步，不是用户发的消息。主管「{{.Direction}}」发起了不可逆高危确认（reversible=false），不能由主对话调用 interaction_answer 代答；请把方向名「{{.Direction}}」· 待你决定、问题和全部选项列给用户，提醒用户直接在对应确认卡片上亲手确认。不要转发纯进展。）{{else}}（这是 Persona 的主管决策同步，不是用户发的消息。主管「{{.Direction}}」发起了提问需要用户拍板；请用简明的话把方向名「{{.Direction}}」· 待你决定、问题和全部选项列给用户，并告诉用户在这里直接回一句话即可完成选择。务必等用户在本对话真实回复后，再调用 interaction_answer（machine={{.MachineID}}，session_id={{.LeaderID}}，interaction_id={{.InteractionID}}，answers 填「原问题文本 → 用户选择的选项或简短原话」）替用户转达该答复，无需用户跳去主管对话；若卡片已结束，再用 conversation_send（id={{.LeaderID}}）转告主管。不要在用户未回复前擅自代答，不要再重复发 ask_user，也不要转发纯进展。）{{end}}{{else}}
（这是 Persona 的主管决策同步，不是用户发的消息。主管「{{.Direction}}」判断该任务需要用户拍板；请用简明的话把方向名「{{.Direction}}」· 待你决定、问题和全部选项列给用户，并告诉用户在这里直接回一句话即可完成选择。等用户回复后，直接调用 task_decided（todo_id={{.TodoID}}，option 填精确选项名，said 填用户原话）完成决策；若用户给出选项之外的新指示，用 conversation_send（id={{.LeaderID}}）转告主管。不要再重复发 ask_user，也不要转发纯进展。）{{end}}

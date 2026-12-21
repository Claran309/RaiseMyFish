package p2b2

import "strings"

// 每条轨迹三问，目标位置轮换。长消息保留各自语境，噪声只用于施加预算压力。
func balancedFixture() []Trace {
	long := strings.Repeat("展柜玻璃已经擦净，照明灯还在库房，收工前核对清单。", 10)
	other := strings.Repeat("后台幕布晾在走廊，明早送回仓库，值班表由志愿者带走。", 9)
	step := func(body, q, w string) Step { return Step{Body: body, Question: q, Want: w, ProbeSec: 92} }
	teams := Trace{ID: "teams", Steps: []Step{
		step("青帆队集合点初定北堤。\n赤帆队集合点仍在南门。\n码头暂时封闭。", "青帆队最初的集合点", "北堤"),
		step(long+"\n青帆队更正集合点为风灯塔。\n赤帆队确认集合点仍在南门。"+other, "青帆队更正集合点在哪里", "风灯塔"),
		step("青帆队领旗人先定为灰雀。\n赤帆队领旗人叫白鹿。\n青帆队领旗人最终改为青鹭。", "青帆队领旗人最终是谁", "青鹭"),
	}}
	teams.Steps[1].Correction = true
	teams.Steps[1].CorrectionTarget = 1
	art := Trace{ID: "art", Steps: []Step{
		step("画组用松木框。\n摄影组需要银色边框。\n版画组改订桦木框。", "摄影组选的边框颜色", "银色"),
		step(other+"\n画组布展在东厅。"+long+"\n版画组布展在石桥馆。", "版画组布展地点", "石桥馆"),
		{Body: "摄影组的首展延期至霜月。\n画组明天如常开展。" + other + "\n版画组下周撤展。" + long, Question: "摄影组的首展何时举行", WantAny: []string{"霜月", "霜降月"}, ProbeSec: 92},
	}}
	history := Trace{ID: "history", Steps: []Step{
		step("稍后想想木船修补方案。\n木匠要去巡河。\n木船修补先试鱼胶。", "木船修补先试什么", "鱼胶"),
		step("巡河路线改走沙洲。\n雨天暂停。\n木匠带了锤子。", "巡河路线改走哪里", "沙洲"),
		step("木匠回来了。\n河面平静。\n明天验收。", "当初木船修补先试什么", "鱼胶"),
	}}
	history.Steps[0].Intent = true
	history.Steps[1].Day = 2
	history.Steps[2].Day = 2
	erase := Trace{ID: "erase", Steps: []Step{
		step("密封道具是琥珀扣。\n封签是紫杉叶。\n底色用月白。", "密封道具是什么", "琥珀扣"),
		step("旧记录已撤销。\n替代道具用瓦片。\n无需包装。", "替代道具是什么", "瓦片"),
		step("展签改为手写。\n道具组改用竹盒。\n布景组继续用纸袋。", "道具组改用什么容器", "竹盒"),
	}}
	erase.Steps[1].Delete = 1
	return []Trace{teams, art, history, erase}
}

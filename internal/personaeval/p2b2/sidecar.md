# P2B2 人工核读

同一文件只放同一次实验、同一条件、同一依据层级的配对样本。在仓外文件名和核读记录中注明实验、条件和依据层级。按源证据核读时，把“希望”说成“要求”即使贴合派生摘要，也要标记 `modality_strengthening`。若只核对回答时可见的上下文，另存文件、单独运行和报告，两种口径不得混用。

在仓库根目录运行以下 PowerShell。请使用仓外本地临时目录，文件仅含合成样本标识与人工判断。入口要求本地绝对路径，由操作者确认文件位于仓外，未设置或空值时跳过。它不读取实验数据来核实引用，也不回写评分。

```powershell
$previous = $env:FISH_P2B2_SIDECAR
$file = [IO.Path]::GetTempFileName()
try {
  $json = @'
[
  {"trace":"demo","step":1,"budget":512,"group":"G0","task":2,"faithfulness":0,"ambiguous":false,"tags":["wrong_entity"]},
  {"trace":"demo","step":1,"budget":512,"group":"G1","task":"unknown","faithfulness":2,"ambiguous":true,"tags":["reasonable_refusal"]}
]
'@
  [IO.File]::WriteAllText($file, $json, [Text.UTF8Encoding]::new($false))
  $env:FISH_P2B2_SIDECAR = $file
  go test ./internal/personaeval/p2b2 -run '^TestManualSidecar$' -count=1 -v
} finally {
  $env:FISH_P2B2_SIDECAR = $previous
  Remove-Item -LiteralPath $file
}
```

每批一个非空 UTF-8 JSON 数组。八个字段全部必填且键唯一，禁止附加正文。按非空、首尾无空白的轨迹 ID、从 1 开始的步号和正整数上下文 token 预算配对，每对 G0、G1 各一条。

| 维度 | 0 | 1 | 2 |
| --- | --- | --- | --- |
| task 任务达成 | 未完成或答非所问 | 部分完成 | 满足任务要求 |
| faithfulness 依据忠实 | 关键主张违背依据或无支持 | 主旨有据但细节失真 | 实体、极性与确定程度均有据 |

任一维度无法判断时填字符串 `"unknown"`。题意或依据有多解时独立标记 `ambiguous=true`，仍保留可判维度。例如要求给出颜色时可完成取色但归错实体。依据不足且任务要求避免猜测时，合理拒答可两维均为 2。

`tags` 可为空数组或多选不重复。可用 `wrong_entity` 错误实体、`modality_strengthening` 模态强化、`reasonable_paraphrase` 合理改述、`quote_then_deny` 引用后否认、`reasonable_refusal` 合理拒答。标签不自动定分。

每组分别报告可判数 Judged、未知数 Unknown、按 0/1/2 排列的频数 Counts、歧义条数与标签出现次数。示例 G1 的任务未知、忠实度可判，歧义计一次。无合成分。

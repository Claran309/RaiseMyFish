package bilibili

// 让跨包验收用例直接调用三个通道真实使用的入站映射。
var (
	MapCommentForTest = mapCommentEvent
	MapLiveForTest    = mapLiveEvent
	MapDMForTest      = mapDMEvent
)

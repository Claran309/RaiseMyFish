package perception

import "errors"

// ErrWatchModalityUnavailable 表示当前进程未配置该看播分路。
var ErrWatchModalityUnavailable = errors.New("看播分路不可用")

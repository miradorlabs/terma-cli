package histmeta

import "github.com/miradorlabs/terma-cli/internal/agents"

func Emit(opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) func(agents.HistorySegment) error {
	if !opts.MetadataOnly {
		return emit
	}
	return func(seg agents.HistorySegment) error {
		seg.NativeLogs, seg.NativeTraces, seg.SupplementalLogs = nil, nil, nil
		return emit(seg)
	}
}

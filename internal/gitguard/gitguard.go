// Package gitguard supplies mandatory options for Git processes owned by the
// ReleasePlane control plane. Repository hooks and filesystem monitors are
// executable configuration, so control-plane Git commands must never inherit
// them from a repository.
package gitguard

const (
	HooksPathOption   = "core.hooksPath=/dev/null"
	FSMonitorOption   = "core.fsmonitor=false"
	LFSCleanOption    = "filter.lfs.clean="
	LFSSmudgeOption   = "filter.lfs.smudge="
	LFSProcessOption  = "filter.lfs.process="
	LFSRequiredOption = "filter.lfs.required=false"
)

// Arguments prepends the non-bypassable configuration used by every
// control-plane Git invocation. Disabling the common Git LFS process/smudge
// driver also prevents checkout from launching a repository-selected helper;
// the raw pointer remains available for deterministic inspection.
func Arguments(arguments ...string) []string {
	result := []string{
		"-c", HooksPathOption,
		"-c", FSMonitorOption,
		"-c", LFSCleanOption,
		"-c", LFSSmudgeOption,
		"-c", LFSProcessOption,
		"-c", LFSRequiredOption,
	}
	return append(result, arguments...)
}

// InDirectory is Arguments with an explicit repository working directory.
func InDirectory(directory string, arguments ...string) []string {
	return Arguments(append([]string{"-C", directory}, arguments...)...)
}

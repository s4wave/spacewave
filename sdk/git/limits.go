package s4wave_git

// MaxStageFileBytes bounds the content of one file in a StageFilesRequest, so
// the request fits in an RPC message of 10 MB.
const MaxStageFileBytes = 8 << 20

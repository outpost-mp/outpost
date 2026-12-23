package main

import "outpost/internal/store"

// Safe saves and the backup format live in internal/store. These names keep
// the call sites in package main unchanged.
var (
	writeFileAtomic       = store.WriteFileAtomic
	writeFileAtomicBackup = store.WriteFileAtomicBackup
	readWithBackup        = store.ReadWithBackup
	writeBackup           = store.WriteBackup
	restoreStaged         = store.RestoreStagedChecked
	backupItems           = store.BackupItems
	verifyBackup          = store.VerifyBackup
	probeSave             = store.ProbeSave
	forgetUnsaved         = store.ForgetUnsaved
)

package main

import "outpost/internal/store"

// Safe saves and the backup format live in internal/store. These names keep
// the call sites in package main unchanged.
var (
	writeFileAtomic       = store.WriteFileAtomic
	createTemp            = store.CreateTemp
	renameSynced          = store.RenameSynced
	syncFile              = store.SyncFile
	flushFile             = store.Flush
	syncTree              = store.SyncTree
	markPart              = store.MarkPart
	markPartOf            = store.MarkPartOf
	partVersion           = store.PartVersion
	trimPart              = store.TrimPart
	dropPart              = store.DropPart
	syncDir               = store.SyncDir
	removeForGood         = store.RemoveTree
	beingRemoved          = store.BeingRemoved
	writeFileAtomicBackup = store.WriteFileAtomicBackup
	readWithBackup        = store.ReadWithBackup
	writeFileAtomicTwice  = store.WriteFileAtomicTwice
	writeBackup           = store.WriteBackup
	restoreStaged         = store.RestoreStagedChecked
	backupItems           = store.BackupItems
	verifyBackup          = store.VerifyBackup
	probeSave             = store.ProbeSave
	forgetUnsaved         = store.ForgetUnsaved
)

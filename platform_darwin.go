// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/macos"
)

func newSystem(db func() *drivedb.DB) cli.System { return macos.NewSystem(db) }

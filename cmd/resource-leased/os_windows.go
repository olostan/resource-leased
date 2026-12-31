// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"log"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"

	"github.com/olostan/resource-leased/internal/install"
)

func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
}

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

type service struct {
	serve func(context.Context) error
	err   error
}

func (s *service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx) }()
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case s.err = <-done:
			status <- svc.Status{State: svc.StopPending}
			if s.err != nil {
				log.Print(s.err)
				return false, 1
			}
			return false, 0
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
			}
		}
	}
}

// runService runs serve under the service manager, if it started us.
func runService(serve func(context.Context) error) (bool, error) {
	is, err := svc.IsWindowsService()
	if err != nil || !is {
		return false, err
	}
	s := &service{serve: serve}
	if err := svc.Run(install.ServiceName, s); err != nil {
		return true, err
	}
	return true, s.err
}

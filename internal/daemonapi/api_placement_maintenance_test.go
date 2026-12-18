package daemonapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/slotdriver"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestPlacementDoctorJobsAndAccess(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "placement-jobs")
	for _, name := range []string{"development", "private"} {
		call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: name, Driver: "host"}})
	}
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "doctor", PlacementProfile: "development"}).Item
	agent, _ := f.AgentClients(t, item.Id)
	refused(t, connect.CodePermissionDenied, agent.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "private"})
	refused(t, connect.CodePermissionDenied, agent.Placements.CollectSlots, &v1.CollectSlotsRequest{})
	job := call(t, agent.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "development"}).Job
	if job.PlacementProfile != "development" {
		t.Fatal(job)
	}
	done := apitest.Wait(t, agent, job)
	if done.GetPlacementCheck() == nil || !done.GetPlacementCheck().Ok {
		t.Fatal(done)
	}
	privateJob := call(t, f.Clients.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "private"}).Job
	refused(t, connect.CodeNotFound, agent.Jobs.GetJob, &v1.GetJobRequest{JobId: privateJob.Id})
	for _, listed := range call(t, agent.Jobs.ListJobs, &v1.ListJobsRequest{}).Jobs {
		if listed.PlacementProfile == "private" {
			t.Fatal("private doctor leaked", listed)
		}
	}
	// A profile writer may cancel its doctor job, even if it finished already.
	call(t, agent.Jobs.CancelJob, &v1.CancelJobRequest{JobId: job.Id})
	collected := call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{})
	apitest.Wait(t, f.Clients, collected.Job)
}
func TestDirectoryCollectKeepsClaimsAndRemembersDeletedProfiles(t *testing.T) {
	t.Parallel()
	directory := apitest.Command(t, "./internal/apitest/directory")
	f := apitest.New(t, apitest.WithConfig(fmt.Sprintf("[slot_drivers.directory]\ncommand=[%q]\n", directory)))
	repo := f.Repository(t, "directory-collection")
	root := filepath.Join(t.TempDir(), "slots")
	settings, _ := structpb.NewStruct(map[string]any{"dir": root})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "directory", Driver: "directory", Config: settings}})
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "claimed", PlacementProfile: "directory"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	claim := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	profiles, err := f.Core().Database().PlacementProfiles()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]string{"dir": root})
	client := slotdriver.Client{Driver: "directory", Path: directory, Config: config}
	orphan, err := client.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "wi-orphan", Owner: profiles.Owner})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := client.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "wi-foreign", Owner: "another-installation"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Destroy(t.Context(), foreign.Handle)
	pending, err := client.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "wi-doctor-pending", Owner: profiles.Owner, Labels: map[string]string{"wi.created": strconv.FormatInt(time.Now().Unix(), 10)}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Destroy(t.Context(), pending.Handle)
	// The same source is reachable through both its profile and pinned history;
	// collecting must not destroy twice or touch another installation.
	first := apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{}).Job)
	if got := first.GetCollectSlots().GetDestroyed(); len(got) != 1 || got[0] != orphan.SlotID {
		t.Fatal(first)
	}
	orphan, err = client.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "wi-orphan", Owner: profiles.Owner})
	if err != nil {
		t.Fatal(err)
	}
	// Erasing the profile must not erase the driver source for orphan collection.
	call(t, f.Clients.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "directory"})
	collected := apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{}).Job)
	destroyed := collected.GetCollectSlots().GetDestroyed()
	if len(destroyed) != 1 || destroyed[0] != orphan.SlotID {
		t.Fatal(collected)
	}
	status, err := client.Status(t.Context(), orphan.Handle)
	if err != nil || status.State != slotprotocol.StateMissing {
		t.Fatal(status, err)
	}
	// Claim remains usable through its pinned driver, config, command, and PATH.
	again := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if again.Id != claim.Id {
		t.Fatal(claim, again)
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED}).Job)
}
func TestDirectoryForcedCloseLeavesOrphanForCollection(t *testing.T) {
	t.Parallel()
	directory := apitest.Command(t, "./internal/apitest/directory")
	root := t.TempDir()
	wrapper := filepath.Join(root, "driver")
	blocked := filepath.Join(root, "block-destroy")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = destroy ] && [ -e %q ]; then echo unavailable >&2; exit 1; fi\nexec %q \"$@\"\n", blocked, directory)
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f := apitest.New(t, apitest.WithConfig(fmt.Sprintf("[slot_drivers.directory]\ncommand=[%q]\n", wrapper)))
	repo := f.Repository(t, "forced-directory-close")
	settings, _ := structpb.NewStruct(map[string]any{"dir": filepath.Join(root, "slots")})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "directory", Driver: "directory", Config: settings}})
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "forced close", PlacementProfile: "directory"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	claim := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Closing with destroy asks the driver to destroy the slot, which fails.
	failedJob := call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED, Destroy: true}).Job
	waitCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, err := f.Clients.Jobs.WatchJob(waitCtx, connect.NewRequest(&v1.WatchJobRequest{JobId: failedJob.Id}))
	if err != nil {
		t.Fatal(err)
	}
	var failed *v1.Job
	for stream.Receive() {
		failed = stream.Msg().Job
	}
	stream.Close()
	if stream.Err() != nil || failed == nil || failed.State != v1.JobState_JOB_STATE_FAILED {
		t.Fatal(failed, stream.Err())
	}
	retained := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item.Checkout.Claim
	if retained == nil || retained.Placement.State != "destroying" {
		t.Fatal(retained)
	}
	refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true})
	done := apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED, Force: true, Destroy: true}).Job)
	if len(done.Warnings) == 0 {
		t.Fatal("missing partial cleanup warning", done)
	}
	closed := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item
	if closed.Checkout.Claim != nil || closed.State != v1.ItemState_ITEM_STATE_CLOSED {
		t.Fatal(closed)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	// A fresh-slot item makes its own slot: the orphan is left for collection.
	next := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "fresh resource", PlacementProfile: "directory", FreshSlot: true}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: next.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	fresh := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: next.Id, SkipSetup: true}).Checkout.Claim
	if fresh.Placement.SlotId == claim.Placement.SlotId {
		t.Fatal("a fresh slot reclaimed a forced-close orphan")
	}
	call(t, f.Clients.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "directory"})

	collected := apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{}).Job)
	destroyed := collected.GetCollectSlots().GetDestroyed()
	if len(destroyed) != 1 || destroyed[0] != claim.Placement.SlotId {
		t.Fatal(collected)
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: next.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED}).Job)
}

func TestDirectoryCreateFailureKeepsPinnedReservation(t *testing.T) {
	t.Parallel()
	directory := apitest.Command(t, "./internal/apitest/directory")
	root := t.TempDir()
	wrapper := filepath.Join(root, "driver")
	marker := filepath.Join(root, "failed-once")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = create ] && [ ! -e %q ]; then touch %q; echo broken; exit 1; fi\nexec %q \"$@\"\n", marker, marker, directory)
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f := apitest.New(t, apitest.WithConfig(fmt.Sprintf("[slot_drivers.directory]\ncommand=[%q]\n", wrapper)))
	repo := f.Repository(t, "directory-retry")
	settings, _ := structpb.NewStruct(map[string]any{"dir": filepath.Join(root, "slots")})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "directory", Driver: "directory", Config: settings}})
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "retry", PlacementProfile: "directory"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	refused(t, connect.CodeInvalidArgument, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true})
	failed := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item.Checkout.Claim
	if failed == nil || failed.Placement.State != "creating" {
		t.Fatal(failed)
	}
	call(t, f.Clients.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "directory"})
	ready := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if ready.Id != failed.Id || ready.Generation != failed.Generation || ready.Placement.SlotId != failed.Placement.SlotId || ready.Placement.State != "ready" {
		t.Fatal(failed, ready)
	}
}

// A remembered driver that can no longer run must not stop collection from
// other drivers; its slots are left alone and reported.
func TestCollectSkipsUnreachableDriverSource(t *testing.T) {
	t.Parallel()
	directory := apitest.Command(t, "./internal/apitest/directory")
	root := t.TempDir()
	wrapper := filepath.Join(root, "gone-driver")
	if err := os.WriteFile(wrapper, []byte(fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", directory)), 0700); err != nil {
		t.Fatal(err)
	}
	f := apitest.New(t, apitest.WithConfig(fmt.Sprintf("[slot_drivers.gone]\ncommand=[%q]\n[slot_drivers.directory]\ncommand=[%q]\n", wrapper, directory)))
	slots := filepath.Join(root, "slots")
	settings, _ := structpb.NewStruct(map[string]any{"dir": filepath.Join(root, "gone-slots")})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "gone", Driver: "gone", Config: settings}})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "gone"}).Job)
	call(t, f.Clients.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "gone"})
	if err := os.Remove(wrapper); err != nil {
		t.Fatal(err)
	}
	settings, _ = structpb.NewStruct(map[string]any{"dir": slots})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "directory", Driver: "directory", Config: settings}})
	profiles, err := f.Core().Database().PlacementProfiles()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]string{"dir": slots})
	orphan, err := (slotdriver.Client{Driver: "directory", Path: directory, Config: config}).Create(t.Context(), slotprotocol.CreateRequest{SlotID: "wi-orphan", Owner: profiles.Owner})
	if err != nil {
		t.Fatal(err)
	}
	collected := apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{}).Job)
	if got := collected.GetCollectSlots().GetDestroyed(); len(got) != 1 || got[0] != orphan.SlotID || len(collected.Warnings) == 0 {
		t.Fatal(collected)
	}
}

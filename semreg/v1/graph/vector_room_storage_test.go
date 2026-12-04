package graph_test

import "sort"

// The storage placement prior state lists resources in presentation order.
// Put that list in kernel wire order before the harness seals the batch.
func gvOrderStoragePlacementResources(batch map[string]any) {
	resources, _ := batch["resource_upserts"].([]any)
	sort.Slice(resources, func(i, j int) bool {
		return resources[i].(map[string]any)["resource_id"].(string) <
			resources[j].(map[string]any)["resource_id"].(string)
	})
}

// Complete the abbreviated native origin and give it a current binding so
// the gate-rule witness reaches catalog basis admission.
func gvCompleteStoragePlacementNativeOrigin(batch map[string]any) {
	relation := batch["relation_upserts"].([]any)[0].(map[string]any)
	origin := relation["origin"].(map[string]any)
	const binding = "binding:synthetic:storage-placement"
	origin["source_id"] = batch["source_id"]
	origin["source_epoch_id"] = batch["source_epoch_id"]
	origin["binding_id"] = binding
	batch["binding_upserts"] = []any{map[string]any{
		"binding_id": binding, "asset_id": batch["asset_id"],
		"source_id": batch["source_id"], "source_epoch_id": batch["source_epoch_id"],
		"driver_generation": batch["driver_generation"],
		"native_resource":   gvEvidenceJSON("storage placement native binding"),
		"state":             "current", "revision": "1",
	}}
}

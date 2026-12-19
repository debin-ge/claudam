package observers

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// orphans finds objects in the platform VMID ranges or naming rules that
// neither a committed intent nor a declaration accounts for (01 §4.5; 04
// §4.7). They are recorded in the orphans table with one event when found
// and one when gone; nothing is ever deleted.
func (o *Observers) orphans(ctx context.Context) (Observation, error) {
	a := o.A
	hostNum := a.Identity().HostNumber
	vms, err := a.PVE.ListVMs(ctx)
	if err != nil {
		return Observation{}, err
	}
	vnets, err := a.PVE.SDNObjects(ctx, "vnets", false)
	if err != nil {
		return Observation{}, err
	}
	owners, err := a.LocalOwners(ctx)
	if err != nil {
		return Observation{}, err
	}
	declared, err := o.declared(ctx)
	if err != nil {
		return Observation{}, err
	}
	found := map[string]bool{}
	for _, v := range vms {
		role, _ := core.ClassifyVMID(hostNum, v.VMID)
		if _, named := core.VMNameFamily(v.Name); role == core.VMIDOutside && !named {
			continue
		}
		key := "vm:" + strconv.Itoa(v.VMID)
		if owners[key] == "" && !declared[key] {
			found[key] = true
		}
	}
	for _, v := range vnets {
		name := v["vnet"]
		if _, marked := core.ParseMarker(v["alias"]); !strings.HasPrefix(name, "tn") && !marked {
			continue
		}
		key := "vnet:" + name
		if owners[key] == "" && !declared[key] {
			found[key] = true
		}
	}
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		known, err := tx.ListOrphans()
		if err != nil {
			return err
		}
		for _, k := range known {
			key := k.ObjectType + ":" + k.ObjectID
			if found[key] {
				continue
			}
			if _, err := tx.RemoveOrphan(k.ObjectType, k.ObjectID); err != nil {
				return err
			}
			if err := orphanEvent(tx, a.Identity().Node, k.ObjectType, k.ObjectID, true); err != nil {
				return err
			}
		}
		for _, key := range sortedKeys(found) {
			typ, id, _ := strings.Cut(key, ":")
			isNew, err := tx.UpsertOrphan(typ, id)
			if err != nil {
				return err
			}
			if isNew {
				if err := orphanEvent(tx, a.Identity().Node, typ, id, false); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return Observation{}, err
	}
	if len(found) > 0 {
		return bad("OrphansFound", strconv.Itoa(len(found))+" orphan object(s) on this host", map[string]any{"objects": sortedKeys(found)}), nil
	}
	return ok(), nil
}

func orphanEvent(tx *sqlite.Tx, node, typ, id string, gone bool) error {
	code, details := resources.EvOrphanVMFound, map[string]any{"gone": gone}
	if typ == "vnet" {
		code, details["vnet"] = resources.EvOrphanVNetFound, id
	} else {
		details["vmid"], _ = strconv.Atoi(id)
	}
	msg := "orphan " + typ + " " + id + " found"
	if gone {
		msg = "orphan " + typ + " " + id + " is gone"
	}
	return reconcile.AppendEvent(tx, code, resources.KindHostConfig, node, msg, details)
}

// declared lists the objects the declarations reference: both VMs and the
// VNet of every Tenant, the VM of every Template and AccessPoint, and the
// platform VNets of both naming families (04 §4.7; a host being migrated
// has the old one until the SDN transaction, 08 rule 3.5).
func (o *Observers) declared(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{"vnet:" + core.VNetGwout: true, "vnet:" + core.VNetPlat: true, "vnet:" + core.LegacyVNetPlat: true}
	err := o.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		ts, err := tx.ListResources(resources.KindTenant)
		if err != nil {
			return err
		}
		for _, r := range ts {
			var s resources.TenantSpec
			if json.Unmarshal(r.SpecBytes, &s) != nil {
				continue
			}
			out["vm:"+strconv.Itoa(s.Gateway.VMID)] = true
			out["vm:"+strconv.Itoa(s.Work.VMID)] = true
			out["vnet:"+s.Network.VNet] = true
		}
		tps, err := tx.ListResources(resources.KindTemplate)
		if err != nil {
			return err
		}
		for _, r := range tps {
			var s resources.TemplateSpec
			if json.Unmarshal(r.SpecBytes, &s) == nil {
				out["vm:"+strconv.Itoa(s.VMID)] = true
			}
		}
		aps, err := tx.ListResources(resources.KindAccessPoint)
		if err != nil {
			return err
		}
		for _, r := range aps {
			var s resources.AccessPointSpec
			if json.Unmarshal(r.SpecBytes, &s) == nil {
				out["vm:"+strconv.Itoa(s.VMID)] = true
			}
		}
		return nil
	})
	return out, err
}

// hostDeclared reports whether the store holds this host's HostConfig
// (04 §4.7: no orphan check before it).
func (o *Observers) hostDeclared(ctx context.Context) (bool, error) {
	found := false
	err := o.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		rs, err := tx.ListResources(resources.KindHostConfig)
		found = len(rs) > 0
		return err
	})
	return found, err
}

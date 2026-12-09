package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/beclab/hass-cli/internal/client"
	"github.com/beclab/hass-cli/internal/cmdutil"
	"github.com/spf13/cobra"
)

const colsAreas = "AREA=area,ENTITY=entity_id,STATE=state,UNIT=unit,NAME=name"

// noArea labels the rows of devices that have not been given an area yet.
const noArea = "(no area)"

// newStateAreasCmd answers "what is in each room and what is it doing" in one
// call. A template cannot: Home Assistant's template functions do not expose an
// entity's category or its device's entry type, so every light came back with
// its firmware, fade times and signal strength, and the whole house with the
// sun, backup and TTS "devices".
func newStateAreasCmd(f *cmdutil.Factory) *cobra.Command {
	var domains, areaFilter []string
	var all bool
	cmd := &cobra.Command{
		Use:     "areas",
		Aliases: []string{"rooms"},
		Short:   "List devices room by room with their state: every area, then devices in no area",
		Long: `List the entities of every area with their state, in one call.

An entity's area is its own, or else its device's. Areas with nothing in them
are listed with "(none)", so "nothing in the bedroom" is an answer too. Devices with no area
come last under "(no area)".

Unless --all is given, what a person would not call a device is left out:
configuration and diagnostic entities (firmware, fade time, signal strength),
hidden ones, entities of service devices (sun, backup, text-to-speech), and,
outside any area, entities that belong to no device (scripts, people, zones).`,
		Example: `  hass-cli state areas
  hass-cli state areas --domain light,switch
  hass-cli state areas --area 客厅`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := f.Client()
			if err != nil {
				return err
			}
			defer c.Close()
			rows, err := areaRows(cmd.Context(), c, domains, areaFilter, all)
			if err != nil {
				return err
			}
			return renderValueCols(f, rows, colsAreas)
		},
	}
	cmd.Flags().StringSliceVar(&domains, "domain", nil, "Only entities in these domains, e.g. light,switch")
	cmd.Flags().StringSliceVar(&areaFilter, "area", nil, "Only these areas, by name or id (case-insensitive)")
	cmd.Flags().BoolVar(&all, "all", false, "Keep configuration, diagnostic, hidden and service entities, and entities with no device")
	return cmd
}

type areaEntry struct {
	AreaID string `json:"area_id"`
	Name   string `json:"name"`
}

type deviceEntry struct {
	ID        string `json:"id"`
	AreaID    string `json:"area_id"`
	EntryType string `json:"entry_type"`
}

type entityEntry struct {
	EntityID       string `json:"entity_id"`
	AreaID         string `json:"area_id"`
	DeviceID       string `json:"device_id"`
	EntityCategory string `json:"entity_category"`
	HiddenBy       string `json:"hidden_by"`
	DisabledBy     string `json:"disabled_by"`
}

func listRegistry[T any](ctx context.Context, c *client.Client, name string) ([]T, error) {
	raw, err := c.ListRegistry(ctx, name)
	if err != nil {
		return nil, err
	}
	var out []T
	err = json.Unmarshal(raw, &out)
	return out, err
}

func areaRows(ctx context.Context, c *client.Client, domains, areaFilter []string, all bool) ([]map[string]any, error) {
	raw, err := c.States(ctx)
	if err != nil {
		return nil, err
	}
	if raw, err = filterStates(raw, domains, ""); err != nil {
		return nil, err
	}
	var states []struct {
		EntityID   string         `json:"entity_id"`
		State      string         `json:"state"`
		Attributes map[string]any `json:"attributes"`
	}
	if err := json.Unmarshal(raw, &states); err != nil {
		return nil, err
	}
	areas, err := listRegistry[areaEntry](ctx, c, "area")
	if err != nil {
		return nil, err
	}
	devices, err := listRegistry[deviceEntry](ctx, c, "device")
	if err != nil {
		return nil, err
	}
	entities, err := listRegistry[entityEntry](ctx, c, "entity")
	if err != nil {
		return nil, err
	}

	deviceByID := map[string]deviceEntry{}
	for _, d := range devices {
		deviceByID[d.ID] = d
	}
	entityByID := map[string]entityEntry{}
	for _, e := range entities {
		entityByID[e.EntityID] = e
	}
	known := map[string]bool{}
	for _, a := range areas {
		known[a.AreaID] = true
	}

	byArea := map[string][]map[string]any{}
	for _, st := range states {
		reg := entityByID[st.EntityID] // zero value: not in the registry (YAML, sun.sun, zone.home)
		dev, hasDevice := deviceByID[reg.DeviceID]
		area := reg.AreaID
		if area == "" && hasDevice {
			area = dev.AreaID
		}
		if !known[area] {
			area = ""
		}
		if !all {
			if reg.EntityCategory != "" || reg.HiddenBy != "" || reg.DisabledBy != "" {
				continue
			}
			if hasDevice && dev.EntryType == "service" {
				continue
			}
			if area == "" && !hasDevice {
				continue
			}
		}
		name, _ := st.Attributes["friendly_name"].(string)
		unit, _ := st.Attributes["unit_of_measurement"].(string)
		byArea[area] = append(byArea[area], map[string]any{
			"entity_id": st.EntityID, "state": st.State, "unit": unit, "name": name,
		})
	}

	wanted := map[string]bool{}
	for _, a := range areaFilter {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			wanted[a] = true
		}
	}
	type group struct{ id, name string }
	groups := []group{}
	for _, a := range areas {
		if len(wanted) == 0 || wanted[strings.ToLower(a.AreaID)] || wanted[strings.ToLower(a.Name)] {
			groups = append(groups, group{a.AreaID, a.Name})
		}
	}
	if len(wanted) > 0 && len(groups) == 0 {
		names := make([]string, 0, len(areas))
		for _, a := range areas {
			names = append(names, a.Name)
		}
		return nil, fmt.Errorf("no area matches %s; areas: %s", strings.Join(areaFilter, ","), strings.Join(names, ", "))
	}
	if len(wanted) == 0 && len(byArea[""]) > 0 {
		groups = append(groups, group{"", noArea})
	}

	rows := []map[string]any{}
	for _, g := range groups {
		members := byArea[g.id]
		if len(members) == 0 {
			rows = append(rows, map[string]any{"area": g.name, "area_id": g.id, "entity_id": "", "state": "", "unit": "", "name": "(none)"})
			continue
		}
		sort.Slice(members, func(i, j int) bool { return members[i]["entity_id"].(string) < members[j]["entity_id"].(string) })
		for _, m := range members {
			m["area"], m["area_id"] = g.name, g.id
			rows = append(rows, m)
		}
	}
	return rows, nil
}

package main

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

func (c *Client) pageHosts(asset *FilesAsset) (pageAllow, bool) {
	if c == nil || asset == nil || !pageEngine(asset.WebEngine) {
		return nil, false
	}
	resp, err := c.GetJSON("/tool/web-player/hosts")
	if err != nil || resp == nil || resp.Data == nil {
		return nil, true
	}
	return hostAllow(resp.Data["connect_hosts"], resp.Data["saas_catalog"], resp.Data["saas_services"]), false
}

func hostAllow(hostsAny, catalogAny, enabledAny any) pageAllow {
	var slots []pageSlot
	add := func(host, port, scheme string, wildcard bool) {
		host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if host == "" {
			return
		}
		if port != "" && scheme != "https" && scheme != "wss" {
			scheme = "https"
		}
		if port == "" {
			scheme = ""
		}
		slots = append(slots, pageSlot{host: host, port: port, scheme: scheme, wildcard: wildcard})
	}
	if rows, ok := hostsAny.([]any); ok {
		for _, item := range rows {
			row, _ := item.(map[string]any)
			if row == nil {
				continue
			}
			state, _ := row["state"].(string)
			paused, _ := row["paused"].(bool)
			if paused || (state != "verified" && state != "grandfathered") {
				continue
			}
			wildcard, _ := row["wildcard"].(bool)
			add(str(row["host"]), str(row["port"]), str(row["scheme"]), wildcard)
		}
	}
	enabled := map[string]bool{}
	if slugs, ok := enabledAny.([]any); ok {
		for _, slug := range slugs {
			if s, ok := slug.(string); ok {
				enabled[s] = true
			}
		}
	}
	if rows, ok := catalogAny.([]any); ok {
		for _, item := range rows {
			row, _ := item.(map[string]any)
			if row == nil || !enabled[str(row["slug"])] {
				continue
			}
			wildcard, _ := row["wildcard"].(bool)
			add(str(row["host"]), "", "", wildcard)
		}
	}
	if len(slots) == 0 {
		return nil
	}
	return func(scheme, host, port string) bool {
		return slotAllows(scheme, host, port, slots)
	}
}

var hostsCmd = &cobra.Command{
	Use:   "hosts",
	Short: "List, add, check, and remove outbound connect hosts",
}

var hostsListCmd = &cobra.Command{
	Use:   "list",
	Short: "Show this game's connect hosts and the staff catalog",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := client.GetJSON("/tool/web-player/hosts")
		if err != nil {
			return err
		}
		return emitOrPrint(resp.Data)
	},
}

var hostsAddHost string
var hostsAddWild bool

var hostsAddCmd = &cobra.Command{
	Use:   "add --host <hostname>",
	Short: "Save a hostname and print its stable TXT value",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := client.PostJSON("/tool/web-player/hosts", map[string]any{"host": hostsAddHost, "wildcard": hostsAddWild})
		if err != nil {
			return err
		}
		return emitOrPrint(resp.Data)
	},
}

var hostsVerifyID string

var hostsVerifyCmd = &cobra.Command{
	Use:   "verify --id <id>",
	Short: "Check the TXT record and mark the host verified",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		id := strings.TrimSpace(hostsVerifyID)
		if _, err := strconv.ParseUint(id, 10, 64); err != nil {
			return usageErrorf("--id must be the host id from hosts add")
		}
		resp, err := client.PostJSON("/tool/web-player/hosts/"+id+"/verify", map[string]any{})
		if err != nil {
			return err
		}
		return emitOrPrint(resp.Data)
	},
}

var hostsRemoveID string

var hostsRemoveCmd = &cobra.Command{
	Use:   "remove --id <id>",
	Short: "Remove one connect host",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		id := strings.TrimSpace(hostsRemoveID)
		if _, err := strconv.ParseUint(id, 10, 64); err != nil {
			return usageErrorf("--id must be the host id")
		}
		resp, err := client.Delete("/tool/web-player/hosts/" + id)
		if err != nil {
			return err
		}
		return emitOrPrint(resp.Data)
	},
}

var saasSlugs string

var saasCmd = &cobra.Command{
	Use:   "saas",
	Short: "Turn staff-published services on for this game",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		var slugs []string
		for _, slug := range strings.Split(saasSlugs, ",") {
			slug = strings.TrimSpace(slug)
			if slug != "" {
				slugs = append(slugs, slug)
			}
		}
		resp, err := client.PutJSON("/tool/web-player/saas", map[string]any{"saas_services": slugs})
		if err != nil {
			return err
		}
		return emitOrPrint(resp.Data)
	},
}

func init() {
	hostsAddCmd.Flags().StringVar(&hostsAddHost, "host", "", "Hostname or https origin")
	hostsAddCmd.Flags().BoolVar(&hostsAddWild, "subdomains", false, "Include subdomains of this apex")
	hostsVerifyCmd.Flags().StringVar(&hostsVerifyID, "id", "", "Host id")
	hostsRemoveCmd.Flags().StringVar(&hostsRemoveID, "id", "", "Host id")
	saasCmd.Flags().StringVar(&saasSlugs, "services", "", "Comma-separated catalog slugs. Empty clears the selection")
	hostsCmd.AddCommand(hostsListCmd, hostsAddCmd, hostsVerifyCmd, hostsRemoveCmd)
}

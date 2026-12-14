package main

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

func (c *Client) pageHosts(asset *FilesAsset) func(string) bool {
	if c == nil || asset == nil || !pageEngine(asset.WebEngine) {
		return nil
	}
	resp, err := c.GetJSON("/tool/web-player/hosts")
	if err != nil || resp == nil || resp.Data == nil {
		return nil
	}
	return hostAllow(resp.Data["connect_hosts"], resp.Data["saas_catalog"], resp.Data["saas_services"])
}

func hostAllow(hostsAny, catalogAny, enabledAny any) func(string) bool {
	exact := map[string]bool{}
	wild := []string{}
	add := func(host string, wildcard bool) {
		host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if host == "" {
			return
		}
		if wildcard {
			wild = append(wild, host)
			return
		}
		exact[host] = true
	}
	if rows, ok := hostsAny.([]any); ok {
		for _, item := range rows {
			row, _ := item.(map[string]any)
			if row == nil || row["state"] != "verified" {
				continue
			}
			wildcard, _ := row["wildcard"].(bool)
			host, _ := row["host"].(string)
			add(host, wildcard)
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
			add(str(row["host"]), wildcard)
		}
	}
	if len(exact) == 0 && len(wild) == 0 {
		return nil
	}
	return func(host string) bool {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if exact[host] {
			return true
		}
		for _, apex := range wild {
			if host == apex || strings.HasSuffix(host, "."+apex) {
				return true
			}
		}
		return false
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
	Short: "Start a TXT check for one hostname",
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

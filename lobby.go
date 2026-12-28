package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

var lobbyDir string
var lobbyTypeFlag string
var lobbySetEnabled string
var lobbySetType string
var lobbySetIce string

var lobbyCmd = &cobra.Command{
	Use:   "lobby",
	Short: "Publish and inspect scripted lobby packs",
}

var lobbyPublishCmd = &cobra.Command{
	Use:   "publish --dir <path>",
	Short: "Pack every .lua and .luau file and upload it for this game",
	Long: "Pack every .lua and .luau file and upload it for this game.\n\n" +
		"New lobbies run the new script. Lobbies that are open keep the script they started with until they close. " +
		"At most three scripts of a game run at the same time. A fourth one starts when all lobbies of an older one are closed.",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		return runLobbyPublish(client, lobbyDir, lobbyTypeFlag)
	},
}

var lobbyListCmd = &cobra.Command{
	Use:   "list",
	Short: "List lobby packs stored for this game",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		return runLobbyList(client)
	},
}

var lobbyStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the pack the next lobby will load",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		return runLobbyStatus(client)
	},
}

var lobbySetCmd = &cobra.Command{
	Use:   "set",
	Short: "Turn the lobby on, choose relay or scripted, and switch TURN",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		return runLobbySet(client, lobbySetEnabled, lobbySetType, lobbySetIce)
	},
}

func init() {
	lobbyPublishCmd.Flags().StringVar(&lobbyDir, "dir", "", "Directory of .lua and .luau files")
	lobbyPublishCmd.Flags().StringVar(&lobbyTypeFlag, "type", "", "relay or scripted (optional)")
	_ = lobbyPublishCmd.MarkFlagRequired("dir")
	lobbySetCmd.Flags().StringVar(&lobbySetEnabled, "enabled", "", "true or false")
	lobbySetCmd.Flags().StringVar(&lobbySetType, "type", "", "relay or scripted")
	lobbySetCmd.Flags().StringVar(&lobbySetIce, "ice", "", "true or false")
}

func normalizeLobbyType(lobbyType string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(lobbyType)) {
	case "", "relay", "scripted", "lua":
		return strings.ToLower(strings.TrimSpace(lobbyType)), nil
	default:
		return "", usageErrorf("lobby_type must be relay or scripted")
	}
}

func runLobbyPublish(client *Client, dir, lobbyType string) error {
	lobbyType, err := normalizeLobbyType(lobbyType)
	if err != nil {
		return err
	}
	files, err := lobbyLuaFiles(dir)
	if err != nil {
		return err
	}
	blob, err := storedZip(files)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(blob)
	checksum := hex.EncodeToString(sum[:])
	tmp, err := os.CreateTemp("", "lobby-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(blob); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()
	resp, _, err := client.PostMultipart(client.filesURL("/tool/lobby/publish"), []formField{
		{"checksum", checksum},
		{"lobby_type", lobbyType},
	}, []formFile{{Field: "file", Path: tmp.Name(), Length: -1}}, nil)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(map[string]any{"ok": true, "checksum": checksum, "data": resp.Data})
	}
	logf("Published lobby pack %s\n", checksum)
	logf("Lobbies that are open keep their script until they close.\n")
	return nil
}

func runLobbyList(client *Client) error {
	resp, err := client.GetJSON("/tool/lobby")
	if err != nil {
		return err
	}
	return emitOrPrint(resp.Data)
}

func lobbySetBody(enabled, lobbyType, ice string) (map[string]any, error) {
	body := map[string]any{}
	if enabled != "" {
		on, err := strconv.ParseBool(enabled)
		if err != nil {
			return nil, usageErrorf("--enabled must be true or false")
		}
		body["enabled"] = on
	}
	if lobbyType != "" {
		normalized, err := normalizeLobbyType(lobbyType)
		if err != nil {
			return nil, err
		}
		body["lobby_type"] = normalized
	}
	if ice != "" {
		on, err := strconv.ParseBool(ice)
		if err != nil {
			return nil, usageErrorf("--ice must be true or false")
		}
		body["ice_enabled"] = on
	}
	if len(body) == 0 {
		return nil, usageErrorf("pass --enabled, --type, or --ice")
	}
	return body, nil
}

func runLobbySet(client *Client, enabled, lobbyType, ice string) error {
	body, err := lobbySetBody(enabled, lobbyType, ice)
	if err != nil {
		return err
	}
	resp, err := client.PutJSON("/tool/lobby", body)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(resp.Data)
	}
	logf("lobby enabled %v type %v ice %v\n", resp.Data["enabled"], resp.Data["lobby_type"], resp.Data["ice_enabled"])
	return nil
}

func runLobbyStatus(client *Client) error {
	resp, err := client.GetJSON("/tool/lobby/status")
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(resp.Data)
	}
	logf("active %v load %v matches %v\n", resp.Data["active_checksum"], resp.Data["load_status"], resp.Data["matches_latest"])
	if l, ok := resp.Data["limits"].(map[string]any); ok {
		logf("plan %v\n", l["plan"])
		printLobbyLimits(l)
	}
	return nil
}

func refusedLobbyExt(ext string) bool {
	switch ext {
	case ".as", ".js", ".mjs", ".cjs", ".ts", ".jsx", ".tsx", ".py", ".gd":
		return true
	default:
		return false
	}
}

func lobbyLuaFiles(dir string) ([]lobbyFile, error) {
	var files []lobbyFile
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		name := info.Name()
		if info.IsDir() {
			if path != dir && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if name == lobbyManifest && filepath.Dir(path) == filepath.Clean(dir) {
			body, err := readLobbyManifest(path)
			if err != nil {
				return err
			}
			files = append(files, lobbyFile{name: lobbyManifest, body: body})
			return nil
		}
		if ext != ".lua" && ext != ".luau" {
			if refusedLobbyExt(ext) {
				return usageErrorf("lobby packs are Luau only; refused %s", path)
			}
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, lobbyFile{name: filepath.ToSlash(rel), body: body})
		return nil
	})
	if err != nil {
		return nil, err
	}
	luau := 0
	for _, f := range files {
		if f.name != lobbyManifest {
			luau++
		}
	}
	if luau == 0 {
		return nil, usageErrorf("no .lua or .luau files under %s", dir)
	}
	return files, nil
}

// lobbyManifest is the pack's declarations (data, boards, uses, http.allow). Slobby reads it from the
// root of the zip, so only the one next to the scripts is packed.
const lobbyManifest = "blazium.json"

const maxLobbyManifestBytes = 16 << 10

func readLobbyManifest(path string) ([]byte, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(body) > maxLobbyManifestBytes {
		return nil, usageErrorf("%s is larger than 16 KiB", path)
	}
	var obj map[string]any
	if json.Unmarshal(body, &obj) != nil || obj == nil {
		return nil, usageErrorf("%s must be a JSON object", path)
	}
	return body, nil
}

type lobbyFile struct {
	name string
	body []byte
}

func storedZip(files []lobbyFile) ([]byte, error) {
	var body []byte
	var central []byte
	var offset uint32
	for _, file := range files {
		name := []byte(file.name)
		sum := crc32.ChecksumIEEE(file.body)
		local := make([]byte, 30+len(name))
		binary.LittleEndian.PutUint32(local[0:], 0x04034b50)
		binary.LittleEndian.PutUint16(local[4:], 20)
		binary.LittleEndian.PutUint32(local[14:], sum)
		binary.LittleEndian.PutUint32(local[18:], uint32(len(file.body)))
		binary.LittleEndian.PutUint32(local[22:], uint32(len(file.body)))
		binary.LittleEndian.PutUint16(local[26:], uint16(len(name)))
		copy(local[30:], name)
		body = append(body, local...)
		body = append(body, file.body...)
		entry := make([]byte, 46+len(name))
		binary.LittleEndian.PutUint32(entry[0:], 0x02014b50)
		binary.LittleEndian.PutUint16(entry[4:], 20)
		binary.LittleEndian.PutUint16(entry[6:], 20)
		binary.LittleEndian.PutUint32(entry[16:], sum)
		binary.LittleEndian.PutUint32(entry[20:], uint32(len(file.body)))
		binary.LittleEndian.PutUint32(entry[24:], uint32(len(file.body)))
		binary.LittleEndian.PutUint16(entry[28:], uint16(len(name)))
		binary.LittleEndian.PutUint32(entry[42:], offset)
		copy(entry[46:], name)
		central = append(central, entry...)
		offset += uint32(len(local) + len(file.body))
	}
	end := make([]byte, 22)
	binary.LittleEndian.PutUint32(end[0:], 0x06054b50)
	binary.LittleEndian.PutUint16(end[8:], uint16(len(files)))
	binary.LittleEndian.PutUint16(end[10:], uint16(len(files)))
	binary.LittleEndian.PutUint32(end[12:], uint32(len(central)))
	binary.LittleEndian.PutUint32(end[16:], offset)
	out := append(body, central...)
	out = append(out, end...)
	return out, nil
}

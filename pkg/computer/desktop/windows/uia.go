//go:build windows

package windows

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// uiaTimeout bounds one read of the tree: PowerShell starts in about a
// second, and a large window takes a few more.
const uiaTimeout = 30 * time.Second

// uiaScript walks the UI Automation control view of one window (or of the
// whole desktop) and prints it as JSON. It runs in Windows PowerShell,
// which every Windows has, so the bridge needs no COM bindings of its own.
// Password fields' values are never read.
const uiaScript = `
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
Add-Type -Namespace OpenSealBridge -Name Dpi -MemberDefinition '[DllImport("user32.dll")] public static extern bool SetProcessDPIAware();'
[void][OpenSealBridge.Dpi]::SetProcessDPIAware()
$max = [int]$env:BRIDGE_MAX_NODES
$walker = [System.Windows.Automation.TreeWalker]::ControlViewWalker
if ($env:BRIDGE_SCOPE -eq 'screen') {
  $root = [System.Windows.Automation.AutomationElement]::RootElement
} else {
  $root = [System.Windows.Automation.AutomationElement]::FromHandle([IntPtr][long]$env:BRIDGE_WINDOW)
}
$script:nodes = New-Object System.Collections.Generic.List[object]
$script:truncated = $false
function Add-Node($element, [int]$depth) {
  if ($script:nodes.Count -ge $max) { $script:truncated = $true; return }
  try { $c = $element.Current } catch { return }
  if ($c.IsOffscreen -and $depth -gt 0) { return }
  $value = ''
  if (-not $c.IsPassword) {
    try { $value = $element.GetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern).Current.Value } catch {}
  }
  $r = $c.BoundingRectangle
  $node = [ordered]@{ d = $depth; r = ($c.ControlType.ProgrammaticName -replace '^ControlType\.', ''); n = $c.Name; v = $value; f = $c.HasKeyboardFocus; e = $c.IsEnabled }
  if (-not $r.IsEmpty -and -not [double]::IsInfinity($r.Width)) {
    $node.x = [int]$r.X; $node.y = [int]$r.Y; $node.w = [int]$r.Width; $node.h = [int]$r.Height
  }
  # A pane or group with nothing to say is only walked through.
  if ($c.Name -or $value -or $c.HasKeyboardFocus -or $depth -eq 0) { $script:nodes.Add($node) }
  $child = $walker.GetFirstChild($element)
  while ($child -ne $null) {
    Add-Node $child ($depth + 1)
    if ($script:truncated) { return }
    $child = $walker.GetNextSibling($child)
  }
}
Add-Node $root 0
$app = ''
try { $app = (Get-Process -Id $root.Current.ProcessId).ProcessName } catch {}
[ordered]@{ app = $app; window = $root.Current.Name; truncated = $script:truncated; nodes = $script:nodes.ToArray() } | ConvertTo-Json -Depth 4 -Compress
`

type uiaNode struct {
	Depth   int    `json:"d"`
	Role    string `json:"r"`
	Name    string `json:"n"`
	Value   string `json:"v"`
	Focused bool   `json:"f"`
	Enabled bool   `json:"e"`
	X       *int   `json:"x"`
	Y       int    `json:"y"`
	Width   int    `json:"w"`
	Height  int    `json:"h"`
}

type uiaTree struct {
	App       string    `json:"app"`
	Window    string    `json:"window"`
	Truncated bool      `json:"truncated"`
	Nodes     []uiaNode `json:"nodes"`
}

func readUIAutomation(ctx context.Context, window uintptr, screen bool, maxNodes int) (desktop.Tree, error) {
	ctx, cancel := context.WithTimeout(ctx, uiaTimeout)
	defer cancel()
	scope := "window"
	if screen {
		scope = "screen"
	}
	// -EncodedCommand takes the script whole; -Command - would run it line
	// by line and break its multi-line blocks.
	units := utf16.Encode([]rune(uiaScript))
	encoded := make([]byte, 0, 2*len(units))
	for _, unit := range units {
		encoded = append(encoded, byte(unit), byte(unit>>8))
	}
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(encoded))
	command.Env = append(os.Environ(), "BRIDGE_SCOPE="+scope, "BRIDGE_WINDOW="+strconv.FormatUint(uint64(window), 10), "BRIDGE_MAX_NODES="+strconv.Itoa(maxNodes))
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return desktop.Tree{}, fmt.Errorf("reading the screen took longer than %s; read the focused window, or fewer nodes", uiaTimeout)
		}
		return desktop.Tree{}, fmt.Errorf("read the screen with UI Automation: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var raw uiaTree
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &raw); err != nil {
		return desktop.Tree{}, fmt.Errorf("read UI Automation's answer: %w", err)
	}
	tree := desktop.Tree{App: raw.App, Window: raw.Window, Truncated: raw.Truncated, Nodes: make([]desktop.Node, 0, len(raw.Nodes))}
	for _, n := range raw.Nodes {
		node := desktop.Node{Depth: n.Depth, Role: n.Role, Name: n.Name, Value: n.Value, Focused: n.Focused, Disabled: !n.Enabled}
		if n.X != nil && n.Width > 0 && n.Height > 0 {
			node.Bounds = image.Rect(*n.X, n.Y, *n.X+n.Width, n.Y+n.Height)
		}
		tree.Nodes = append(tree.Nodes, node)
	}
	return tree, nil
}

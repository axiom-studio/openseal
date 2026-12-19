package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// System lists and opens the apps of the Windows Start menu.
type System struct{}

// startApp is one row of Get-StartApps.
type startApp struct {
	Name  string `json:"Name"`
	AppID string `json:"AppID"`
}

// Installed lists the Start menu's apps with Get-StartApps: desktop apps
// (their shortcuts) and Store apps alike.
func (System) Installed(ctx context.Context) ([]App, error) {
	out, err := powershell(ctx, nil, "Get-StartApps | Select-Object Name, AppID | ConvertTo-Json -Compress")
	if err != nil {
		return nil, fmt.Errorf("list the Start menu's apps: %w", err)
	}
	out = []byte(strings.TrimSpace(string(out)))
	if len(out) == 0 {
		return nil, nil
	}
	var rows []startApp
	// One app comes back as an object, not a list.
	if out[0] == '{' {
		var row startApp
		if err := json.Unmarshal(out, &row); err != nil {
			return nil, fmt.Errorf("read the Start menu's apps: %w", err)
		}
		rows = []startApp{row}
	} else if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("read the Start menu's apps: %w", err)
	}
	installed := make([]App, 0, len(rows))
	for _, row := range rows {
		if row.Name != "" && row.AppID != "" {
			installed = append(installed, App{Name: row.Name, ID: row.AppID})
		}
	}
	return installed, nil
}

// Launch opens the app through shell:AppsFolder, as the Start menu does.
// The id goes in through the environment, never into the command's text.
func (System) Launch(ctx context.Context, app App) error {
	_, err := powershell(ctx, []string{"HELLOSEAL_APP_ID=" + app.ID},
		`Start-Process -FilePath ('shell:AppsFolder\' + $env:HELLOSEAL_APP_ID)`)
	if err != nil {
		return fmt.Errorf("open %s: %w", app.Name, err)
	}
	return nil
}

// powershell runs command without a window and returns what it printed;
// an error carries what it printed to stderr.
func powershell(ctx context.Context, env []string, command string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(os.Environ(), env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return nil, fmt.Errorf("%w: %s", err, message)
		}
		return nil, err
	}
	return out, nil
}

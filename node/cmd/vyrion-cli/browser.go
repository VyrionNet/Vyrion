package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// openBrowser opens the wallet in a chrome-less app window when possible
// (Edge/Chrome --app), otherwise the default browser.
func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
			if base == "" {
				continue
			}
			for _, exe := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
				p := filepath.Join(base, exe)
				if _, err := os.Stat(p); err == nil {
					return exec.Command(p, "--app="+url, "--window-size=1280,860").Start()
				}
			}
		}
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		if _, err := os.Stat("/Applications/Google Chrome.app"); err == nil {
			return exec.Command("open", "-na", "Google Chrome", "--args", "--app="+url).Start()
		}
		return exec.Command("open", url).Start()
	default:
		for _, b := range []string{"chromium", "chromium-browser", "google-chrome", "microsoft-edge"} {
			if p, err := exec.LookPath(b); err == nil {
				return exec.Command(p, "--app="+url).Start()
			}
		}
		return exec.Command("xdg-open", url).Start()
	}
}

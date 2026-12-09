//go:build !windows

package tools

func BashPath() (string, error) {
	return "bash", nil
}

package http

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/A2gent/brute/internal/config"
)

const maxStepsSettingKey = "AAGENT_MAX_STEPS"

const defaultMaxSteps = 100

func parseMaxStepsSetting(value string) (int, error) {
	maxSteps, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || maxSteps <= 0 {
		return 0, fmt.Errorf("%s must be a whole number greater than 0", maxStepsSettingKey)
	}
	return maxSteps, nil
}

func (s *Server) effectiveMaxSteps() int {
	if s == nil || s.config == nil || s.config.MaxSteps <= 0 {
		return defaultMaxSteps
	}
	return s.config.MaxSteps
}

func (s *Server) saveMaxSteps(maxSteps int) error {
	if s.config == nil {
		return fmt.Errorf("configuration is unavailable")
	}
	previous := s.config.MaxSteps
	if previous == maxSteps {
		return nil
	}
	s.config.MaxSteps = maxSteps
	if err := s.config.Save(config.GetConfigPath()); err != nil {
		s.config.MaxSteps = previous
		return err
	}
	return nil
}

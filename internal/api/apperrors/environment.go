package apperrors

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/system"
)

type envContextKey struct{}

var installEnvironmentKey = envContextKey{}

// WithInstallEnvironment returns a copy of ctx carrying the install environment so downstream error handlers can surface environment-aware operator guidance without the error site itself needing to know how javinizer was installed.
func WithInstallEnvironment(ctx context.Context, env system.Environment) context.Context {
	return context.WithValue(ctx, installEnvironmentKey, env)
}

// InstallEnvironmentFromContext extracts the install environment stamped by WithInstallEnvironment.
func InstallEnvironmentFromContext(ctx context.Context) (system.Environment, bool) {
	env, ok := ctx.Value(installEnvironmentKey).(system.Environment)
	return env, ok
}

// AllowedDirsEmptyOperatorMessage returns install-environment-aware guidance for the "no allowed directories configured" failure.
func AllowedDirsEmptyOperatorMessage(env system.Environment) string {
	switch env {
	case system.EnvironmentDesktop:
		return "Open Settings → Security to add directories to the allowed list"
	case system.EnvironmentDocker:
		return "Mount a directory into the container and add it to api.security.allowed_directories in your configuration file"
	default:
		return ErrAllowedDirsEmpty.OperatorMessage
	}
}

func operatorMessageFor(err *PathError, ctx context.Context) string {
	if ctx == nil {
		return err.OperatorMessage
	}
	if err.Code == CodeAllowedDirsEmpty {
		if env, ok := InstallEnvironmentFromContext(ctx); ok {
			return AllowedDirsEmptyOperatorMessage(env)
		}
	}
	return err.OperatorMessage
}

func requestContext(c *gin.Context) context.Context {
	if c == nil || c.Request == nil {
		return nil
	}
	return c.Request.Context()
}

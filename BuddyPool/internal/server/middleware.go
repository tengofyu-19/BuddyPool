package server

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/security"
)

// SecurityMiddleware validates Host and Origin headers to protect localhost from DNS rebinding / CSRF.
func SecurityMiddleware(allowedHost string) gin.HandlerFunc {
	return func(c *gin.Context) {
		host := c.Request.Host
		// Strip port if present
		if colon := strings.Index(host, ":"); colon != -1 {
			host = host[:colon]
		}

		// Allow localhost and 127.0.0.1 by default
		if host != "localhost" && host != "127.0.0.1" && host != allowedHost {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "Forbidden: invalid host header",
			})
			return
		}

		// Check Origin on mutating requests
		origin := c.Request.Header.Get("Origin")
		if origin != "" {
			if !strings.HasPrefix(origin, "http://localhost") &&
				!strings.HasPrefix(origin, "http://127.0.0.1") &&
				!strings.HasPrefix(origin, "https://localhost") &&
				!strings.HasPrefix(origin, "https://127.0.0.1") {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"error": "Forbidden: untrusted origin",
				})
				return
			}
		}

		// Set secure headers
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("X-XSS-Protection", "1; mode=block")

		// Restrict CORS
		c.Header("Access-Control-Allow-Origin", origin)
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, X-CSRF-Token")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}

		c.Next()
	}
}

// GatewayAuthMiddleware validates incoming API Keys (`bp-...`).
func GatewayAuthMiddleware(keyMgr *apikey.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": gin.H{
					"message": "Missing Authorization header. Expected 'Bearer bp-...'",
					"type":    "invalid_request_error",
					"code":    "unauthorized",
				},
			})
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": gin.H{
					"message": "Malformed Authorization header format. Expected 'Bearer bp-...'",
					"type":    "invalid_request_error",
					"code":    "unauthorized",
				},
			})
			return
		}

		rawKey := strings.TrimSpace(parts[1])
		key, err := keyMgr.AuthenticateKey(rawKey)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": gin.H{
					"message": err.Error(),
					"type":    "authentication_error",
					"code":    "invalid_api_key",
				},
			})
			return
		}

		// Store authenticated key in gin context
		c.Set("api_key", key)
		c.Next()
	}
}

// AdminAuthMiddleware protects management APIs using an Admin Token / Password.
func AdminAuthMiddleware(adminToken string, csrfMgr *security.CSRFManager) gin.HandlerFunc {
	return func(c *gin.Context) {
		// If adminToken is empty, allow for initial setup
		if adminToken == "" {
			c.Next()
			return
		}

		token := c.GetHeader("X-Admin-Token")
		if token == "" {
			authHeader := c.GetHeader("Authorization")
			if strings.HasPrefix(authHeader, "Bearer ") {
				token = strings.TrimPrefix(authHeader, "Bearer ")
			}
		}

		if token != adminToken {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Unauthorized: invalid or missing admin credentials",
			})
			return
		}

		// CSRF check for mutating methods (POST, PUT, DELETE)
		if c.Request.Method == "POST" || c.Request.Method == "PUT" || c.Request.Method == "DELETE" {
			csrfToken := c.GetHeader("X-CSRF-Token")
			// Allow if admin bearer token is provided explicitly, or validate CSRF
			if csrfToken != "" && !csrfMgr.ValidateToken(csrfToken) {
				// CSRF failed
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"error": "Forbidden: invalid CSRF token",
				})
				return
			}
		}

		c.Next()
	}
}

func GetContextAPIKey(c *gin.Context) *models.APIKey {
	val, exists := c.Get("api_key")
	if !exists {
		return nil
	}
	key, ok := val.(*models.APIKey)
	if !ok {
		return nil
	}
	return key
}

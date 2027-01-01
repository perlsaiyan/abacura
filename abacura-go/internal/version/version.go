package version

// Version is the single source of truth for Abacura's release version across
// CLI output, daemon banners, GMCP Core.Hello, and MCP serverInfo.
// It can also be overridden at build time via:
//
//	-ldflags "-X github.com/perlsaiyan/abacura/abacura-go/internal/version.Version=x.y.z"
var Version = "1.2.4"

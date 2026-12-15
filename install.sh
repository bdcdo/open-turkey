#!/bin/bash
# =============================================================================
# Open Turkey installation script
# Command-line productivity blocker for Linux
#
# This script builds and installs Open Turkey.
# Run it as root or through sudo.
# =============================================================================

set -euo pipefail

# Check for root privileges.
# Open Turkey needs these privileges to
#   - copy the executable to /usr/local/bin
#   - install the systemd service
#   - create the database directory
if [ "$(id -u)" -ne 0 ]; then
    echo "Error: run this script as root."
    echo "Usage: sudo ./install.sh"
    exit 1
fi

# Change to the project directory
# so make can find the Makefile.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

# Build the binary.
echo "==> Step 1/2: Building Open Turkey..."
make build

# Install the executable and service and configure systemd.
echo "==> Step 2/2: Installing Open Turkey..."
make install

# Show usage instructions after successful installation.
echo ""
echo "============================================="
echo "  Open Turkey installed successfully!"
echo "============================================="
echo ""
echo "Useful commands:"
echo "  open-turkey block create <block>                  - Create a block"
echo "  open-turkey block add-site <block> <domain>...    - Add sites to a block"
echo "  open-turkey block remove-site <block> <domain>... - Remove sites from a block"
echo "  open-turkey start <block>                         - Activate a block"
echo "  open-turkey stop <block>                          - Deactivate an unlocked block"
echo "  open-turkey status                                - Show block status"
echo ""
echo "Service management:"
echo "  systemctl status open-turkey   - Check service status"
echo "  systemctl restart open-turkey  - Restart the service"
echo "  journalctl -u open-turkey -f   - Follow the service logs"
echo ""

# =============================================================================
# Open Turkey - Makefile
# Command-line productivity blocker for Linux
# =============================================================================

# Name of the binary built by Go
BINARY_NAME=open-turkey

# Name of the installed binary
# Use open-turkey-bin for the executable so the wrapper can have
# the open-turkey name that users type at the command line.
BINARY_INSTALLED=open-turkey-bin

# Installation directory for both executables
INSTALL_PATH=/usr/local/bin

# Passwordless sudo rule
# Use a separate drop-in file under /etc/sudoers.d/ so we can
# remove the rule without editing /etc/sudoers directly.
SUDOERS_FILE=/etc/sudoers.d/open-turkey

# Directory for the systemd service unit
SERVICE_PATH=/etc/systemd/system

# SQLite database directory
DB_DIR=/var/lib/open-turkey

# Include Go installations under /usr/local/go/bin in PATH.
export PATH := /usr/local/go/bin:$(PATH)

# -------------------------------------------------------
# Build the binary.
# Set CGO_ENABLED=0 because modernc.org/sqlite is a pure Go
# implementation that requires no C toolchain.
# -------------------------------------------------------
.PHONY: build
build:
	@echo ">> Building $(BINARY_NAME)..."
	CGO_ENABLED=0 go build -o $(BINARY_NAME) ./cmd/open-turkey

# -------------------------------------------------------
# Build and install the binary, copy the systemd service unit,
# create the database directory, configure sudoers and install
# the wrapper script.
#
# After installation, users can run commands such as
#   open-turkey start ...
# without typing sudo or entering a password.
# -------------------------------------------------------
.PHONY: install
install: build
	@echo ">> Installing the executable as $(BINARY_INSTALLED)..."
	# Install the executable under a separate name so the wrapper
	# can use the name open-turkey.
	# Copy to a temporary file and rename it atomically.
	# This avoids "Text file busy" (ETXTBSY) while the daemon
	# is running the existing binary.
	tmp="$(INSTALL_PATH)/.$(BINARY_INSTALLED).tmp.$$"; \
	cp $(BINARY_NAME) "$$tmp"; \
	chmod 755 "$$tmp"; \
	mv -f "$$tmp" $(INSTALL_PATH)/$(BINARY_INSTALLED)

	@echo ">> Creating the wrapper at $(INSTALL_PATH)/$(BINARY_NAME)..."
	# When users type open-turkey, they run this wrapper.
	# It runs open-turkey-bin via sudo.
	# exec replaces the shell with sudo so the process tree
	# contains no extra shell process.
	# "$$@" forwards all arguments, including commands such as start and block.
	printf '#!/bin/bash\n\
# Open Turkey wrapper\n\
# Run open-turkey-bin through sudo transparently.\n\
# The rule in /etc/sudoers.d/open-turkey allows this without a password.\n\
# exec replaces the shell with sudo so no extra shell stays running.\n\
exec sudo $(INSTALL_PATH)/$(BINARY_INSTALLED) "$$@"\n' > $(INSTALL_PATH)/$(BINARY_NAME)
	chmod 755 $(INSTALL_PATH)/$(BINARY_NAME)

	@echo ">> Configuring passwordless sudo..."
	# This sudoers rule allows any user to run open-turkey-bin
	# as root without a password.
	#   ALL ALL=(root) NOPASSWD: /usr/local/bin/open-turkey-bin
	#    |   |    |       |
	#    |   |    |       +-- no password prompt
	#    |   |    +---------- run as root
	#    |   +--------------- on any host
	#    +------------------- any user
	#
	# Mode 0440 grants read access only to root and the root group.
	# sudo rejects insecure permissions on configuration files.
	printf 'ALL ALL=(root) NOPASSWD: $(INSTALL_PATH)/$(BINARY_INSTALLED)\n' > $(SUDOERS_FILE)
	chmod 440 $(SUDOERS_FILE)

	@echo ">> Installing the systemd service..."
	cp systemd/open-turkey.service $(SERVICE_PATH)/open-turkey.service
	chmod 644 $(SERVICE_PATH)/open-turkey.service

	@echo ">> Creating the database directory at $(DB_DIR)..."
	mkdir -p $(DB_DIR)

	@echo ">> Enabling and starting the service..."
	systemctl daemon-reload
	systemctl enable open-turkey.service
	systemctl start open-turkey.service

	@echo ">> Installation complete!"

# -------------------------------------------------------
# Stop and disable the service, then remove its unit,
# executables and sudo rule.
# -------------------------------------------------------
.PHONY: uninstall
uninstall:
	@echo ">> Stopping the service..."
	-systemctl stop open-turkey.service

	@echo ">> Disabling the service..."
	-systemctl disable open-turkey.service

	@echo ">> Removing the service unit..."
	rm -f $(SERVICE_PATH)/open-turkey.service
	systemctl daemon-reload

	@echo ">> Removing the wrapper and executable..."
	rm -f $(INSTALL_PATH)/$(BINARY_NAME)
	rm -f $(INSTALL_PATH)/$(BINARY_INSTALLED)

	@echo ">> Removing the sudoers rule..."
	rm -f $(SUDOERS_FILE)

	@echo ">> Uninstall complete!"

# -------------------------------------------------------
# Remove build artifacts.
# -------------------------------------------------------
.PHONY: clean
clean:
	@echo ">> Removing build artifacts..."
	rm -f $(BINARY_NAME)
	@echo ">> Cleanup complete!"

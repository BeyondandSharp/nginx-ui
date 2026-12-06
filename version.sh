#!/bin/bash

# Version validation regex pattern
VALID_VERSION_REGEX='^v?[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9\.]+)?$'

# Resolve version: non-interactive `bump <version>` mode or interactive prompt
if [[ "$1" == "bump" ]]; then
    VERSION="$2"
    if [[ -z "$VERSION" ]]; then
        echo "Error: missing version argument. Usage: ./version.sh bump <version>"
        exit 1
    fi
    if [[ ! "${VERSION#v}" =~ $VALID_VERSION_REGEX ]]; then
        echo "Error: Invalid version format. Please use semantic versioning (e.g. 2.0.0, v2.0.1-beta.1)"
        exit 1
    fi
    echo "Bumping to version: ${VERSION}"
else
    # Prompt for version input
    while true; do
        read -p "Enter version number: " VERSION

        # Remove 'v' prefix for validation
        if [[ "${VERSION#v}" =~ $VALID_VERSION_REGEX ]]; then
            # Show confirmation prompt with original input
            echo "You entered version: ${VERSION}"
            read -p "Is this correct? [Y/n] " confirm
            case "$confirm" in
                [Yy]|[Yy][Ee][Ss]|"")
                    break
                    ;;
                [Nn]|[Nn][Oo])
                    echo "Restarting version input..."
                    continue
                    ;;
                *)
                    echo "Invalid input, please answer Y/n"
                    continue
                    ;;
            esac
        else
            echo "Error: Invalid version format. Please use semantic versioning (e.g. 2.0.0, v2.0.1-beta.1)"
        fi
    done
fi

# The version lives in a single file. The frontend reads it, the backend embeds
# it through cmd/version/generate.go, and the release preflight compares it
# with the tag.
version_file="app/src/version.json"
tmp_file="${version_file}.tmp.$$"
sed "s/\"version\"[[:space:]]*:[[:space:]]*\"[^\"]*\"/\"version\": \"${VERSION#v}\"/" "$version_file" > "$tmp_file"
mv "$tmp_file" "$version_file"
echo "Updated $version_file to version ${VERSION#v}"

# The Helm chart pulls the image tagged with its appVersion by default, so the
# chart follows every release; it is derived, not set by hand.
bash "$(dirname "$0")/scripts/sync-version.sh"

# Build app
echo "Building app..."
bun run build
if [ $? -ne 0 ]; then
    echo "Error: Build failed"
    exit 1
fi

# Run go generate
echo "Generating Go code..."
go generate
if [ $? -ne 0 ]; then
    echo "Error: go generate failed"
    exit 1
fi

echo "Version update and generation completed successfully"

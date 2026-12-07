#!/bin/sh
# Copyright 2026 HostAtlas Technologies LLC
# SPDX-License-Identifier: Apache-2.0
#
# Uploads the bucket layout built by tools/releaselayout to Cloudflare R2
# (releases.smartdisk.io). Runs only in the release workflow on a tag.
#
#   scripts/publish-r2.sh [dist/publish]
#
# Environment: R2_ACCOUNT_ID, R2_BUCKET, AWS_ACCESS_KEY_ID,
# AWS_SECRET_ACCESS_KEY. DRY_RUN=1 prints the commands instead.
#
# Order matters: the immutable version folder first, then latest/, then the
# install script, and version.json last — clients never see a manifest that
# points at files which are not uploaded yet.
set -eu

SRC="${1:-dist/publish}"
: "${R2_ACCOUNT_ID:?R2_ACCOUNT_ID is required}"
: "${R2_BUCKET:?R2_BUCKET is required}"
ENDPOINT="https://$R2_ACCOUNT_ID.r2.cloudflarestorage.com"
DEST="s3://$R2_BUCKET"

# R2 does not implement the newer default S3 integrity checksums.
export AWS_DEFAULT_REGION=auto
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
export AWS_RESPONSE_CHECKSUM_VALIDATION=when_required

s3() {
	if [ -n "${DRY_RUN:-}" ]; then
		echo "aws s3 $*"
	else
		aws --endpoint-url "$ENDPOINT" s3 "$@"
	fi
}

tag="$(find "$SRC" -mindepth 1 -maxdepth 1 -type d -name 'v*' -exec basename {} \;)"
if [ -z "$tag" ] || [ "$(printf '%s\n' "$tag" | wc -l)" -ne 1 ]; then
	echo "publish-r2: expected exactly one version folder in $SRC" >&2
	exit 1
fi
[ -f "$SRC/version.json" ] || { echo "publish-r2: $SRC/version.json missing" >&2; exit 1; }
[ -f "$SRC/install.sh" ] || { echo "publish-r2: $SRC/install.sh missing" >&2; exit 1; }

# A published version is immutable: never overwrite it.
if [ -z "${DRY_RUN:-}" ] && s3 ls "$DEST/$tag/checksums.txt" >/dev/null 2>&1; then
	echo "publish-r2: $tag is already published — refusing to overwrite" >&2
	exit 1
fi

echo "Publishing $tag to $DEST"
s3 cp --recursive "$SRC/$tag" "$DEST/$tag/" \
	--cache-control "public, max-age=31536000, immutable"
s3 sync --delete "$SRC/latest" "$DEST/latest/" \
	--cache-control "public, max-age=300"
s3 cp "$SRC/install.sh" "$DEST/install.sh" \
	--content-type "text/plain; charset=utf-8" --cache-control "public, max-age=300"
s3 cp "$SRC/version.json" "$DEST/version.json" \
	--content-type "application/json" --cache-control "public, max-age=60"
echo "Published $tag."

#!/bin/sh
# V6, in a throwaway node container with network: Meridian and Claude Code from
# npm, into a volume the lab containers (which have no network) mount.
npm install -g --prefix /opt/v6 @rynfar/meridian @anthropic-ai/claude-code 2>&1 | tail -5
/opt/v6/bin/meridian --version; /opt/v6/bin/claude --version; node --version

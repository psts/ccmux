#!/bin/sh
case "$1" in
  *Username*|*username*) printf '%s\n' 'x-access-token' ;;
  *) printf '%s\n' "${GITHUB_TOKEN:-}" ;;
esac

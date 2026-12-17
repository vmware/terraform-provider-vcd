# GOSEC_VERSION is the version of github.com/securego/gosec/v2/cmd/gosec installed with 'go install'.
# It can be a release tag or a pseudo-version.
# v2.30.0 type-checks large packages in incomplete chunks (https://github.com/securego/gosec/issues/1828).
# The fix is on master but not released yet, so this pins the master commit that contains it.
# Switch back to a release tag once one newer than v2.30.0 is available.
export GOSEC_VERSION=v2.30.1-0.20261026162949-ff25931a2edd

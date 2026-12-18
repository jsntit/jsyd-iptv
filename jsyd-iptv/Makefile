# SPDX-License-Identifier: MIT
include $(TOPDIR)/rules.mk

PKG_NAME:=jsyd-iptv
PKG_VERSION:=1.0.0
PKG_RELEASE:=10

PKG_LICENSE:=MIT
PKG_MAINTAINER:=jsntit

include $(INCLUDE_DIR)/package.mk

ifeq ($(ARCH),aarch64)
  JSYD_GOARCH:=arm64
else ifeq ($(ARCH),x86_64)
  JSYD_GOARCH:=amd64
else ifeq ($(ARCH),arm)
  JSYD_GOARCH:=arm
  JSYD_GOEXTRA:=GOARM=7
else ifeq ($(ARCH),mipsel)
  JSYD_GOARCH:=mipsle
  JSYD_GOEXTRA:=GOMIPS=softfloat
else ifeq ($(ARCH),mips)
  JSYD_GOARCH:=mips
  JSYD_GOEXTRA:=GOMIPS=softfloat
else
  JSYD_GOARCH:=$(ARCH)
endif

GO_BIN:=$(or $(wildcard $(STAGING_DIR_HOSTPKG)/bin/go),$(shell command -v go 2>/dev/null))
ifeq ($(GO_BIN),)
  PKG_BUILD_DEPENDS:=golang/host
endif

define Package/jsyd-iptv
  SECTION:=net
  CATEGORY:=Network
  TITLE:=Jiangsu Mobile IPTV Playlist & EPG Generator (Go)
  URL:=https://github.com/jsntit/jsyd-iptv
  DEPENDS:=+ca-bundle
endef

define Package/jsyd-iptv/description
  Jiangsu Mobile IPTV playlist (M3U / DIYP / FongMi / TVBox) and 8-day EPG
  generator with CDN speed testing, local logo caching, and optional built-in
  HTTP server or uhttpd static hosting mode (--static).
endef

define Package/jsyd-iptv/conffiles
/etc/config/jsyd-iptv
endef

define Build/Prepare
	mkdir -p $(PKG_BUILD_DIR)
	$(CP) $(CURDIR)/src/* $(PKG_BUILD_DIR)/
endef

define Build/Compile
	@if [ -z "$(GO_BIN)" ]; then \
		echo "ERROR: go compiler not found in PATH or STAGING_DIR_HOSTPKG"; \
		exit 1; \
	fi
	cd $(PKG_BUILD_DIR) && \
		CGO_ENABLED=0 GOOS=linux GOARCH=$(JSYD_GOARCH) $(JSYD_GOEXTRA) \
		$(GO_BIN) build -trimpath -ldflags="-s -w" -o $(PKG_BUILD_DIR)/jsyd-iptv .
endef

define Package/jsyd-iptv/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/jsyd-iptv $(1)/usr/bin/jsyd-iptv

	$(INSTALL_DIR) $(1)/usr/libexec
	$(INSTALL_BIN) ./files/jsyd-iptv-run.sh $(1)/usr/libexec/jsyd-iptv-run

	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) ./files/jsyd-iptv.config $(1)/etc/config/jsyd-iptv

	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/jsyd-iptv.init $(1)/etc/init.d/jsyd-iptv

	$(INSTALL_DIR) $(1)/etc/uci-defaults
	$(INSTALL_BIN) ./files/jsyd-iptv.uci-defaults $(1)/etc/uci-defaults/99-jsyd-iptv
endef

define Package/jsyd-iptv/prerm
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && exit 0
/etc/init.d/jsyd-iptv stop >/dev/null 2>&1 || true
/etc/init.d/jsyd-iptv disable >/dev/null 2>&1 || true
exit 0
endef

$(eval $(call BuildPackage,jsyd-iptv))

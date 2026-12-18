# SPDX-License-Identifier: MIT
include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-jsyd-iptv
PKG_VERSION:=1.0.0
PKG_RELEASE:=7
PKG_LICENSE:=MIT
PKG_MAINTAINER:=jsntit

LUCI_TITLE:=LuCI Support for Jiangsu Mobile IPTV (jsyd-iptv)
LUCI_DEPENDS:=+luci-base +jsyd-iptv +ucode +ucode-mod-fs +ucode-mod-uci
LUCI_PKGARCH:=all

define Package/luci-app-jsyd-iptv/postinst
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && exit 0
rm -rf /tmp/luci-indexcache /tmp/luci-modulecache >/dev/null 2>&1 || true
[ -x /etc/init.d/rpcd ] && /etc/init.d/rpcd reload >/dev/null 2>&1 || true
exit 0
endef

include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage - OpenWrt buildroot signature

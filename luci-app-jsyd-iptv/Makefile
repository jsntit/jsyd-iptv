# SPDX-License-Identifier: MIT
include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-jsyd-iptv
PKG_VERSION:=1.0.0
PKG_RELEASE:=1
PKG_LICENSE:=MIT
PKG_MAINTAINER:=jsntit

LUCI_TITLE:=LuCI Support for Jiangsu Mobile IPTV (jsyd-iptv)
LUCI_DEPENDS:=+luci-base +jsyd-iptv
LUCI_PKGARCH:=all

include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage - OpenWrt buildroot signature

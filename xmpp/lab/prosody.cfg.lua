-- the normal modules of prosody for a chat of two people, with its flat files. what is not
-- normal: no federation, and an api that only the probe may call, see mod_lab.lua. the names
-- of the domains are the ones of ejabberd.yml.
plugin_paths = { "/etc/prosody/modules" }
pidfile = "/var/run/prosody/prosody.pid"
log = { warn = "*console" }

modules_enabled = {
	"disco", "roster", "saslauth", "tls", "blocklist", "bookmarks", "carbons", "limits", "pep", "private",
	"smacks", "vcard4", "vcard_legacy", "csi_simple", "ping", "time",
	"uptime", "version", "mam",
}
modules_disabled = { "s2s", "register_ibr" }

c2s_ports = { 5222 }
c2s_direct_tls_ports = { 5223 }
c2s_require_encryption = true
ssl = { certificate = "/lab/cert.pem", key = "/lab/key.pem" }
limits = { c2s = { rate = "10kb/s" } }

http_ports = { 5280 }
http_interfaces = { "*" }
https_ports = {}
http_default_host = "chat.test"

authentication = "internal_hashed"
storage = "internal"
archive_expires_after = "30d"
-- off, until the account turns it on.
default_archive_policy = false

VirtualHost "chat.test"
	modules_enabled = { "lab" }
VirtualHost "sql.test"
VirtualHost "other.test"
-- here the archive starts with the first look of the account into it.
VirtualHost "open.test"
	default_archive_policy = true
	mam_smart_enable = true
VirtualHost "bare.test"
	modules_disabled = { "mam" }
-- flat files have a limit for the archive of one account, which is 10000 messages normally.
VirtualHost "small.test"
	storage_archive_item_limit = 100

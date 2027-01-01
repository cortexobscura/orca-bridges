-- a small api for the lab, with the names and the arguments of the commands of ejabberd that
-- the probe uses. only the address of the probe can call it.
module:depends("http");
local json = require "util.json";
local users = require "core.usermanager";
local prep = require "util.encodings".stringprep.nodeprep;
local jid = require "util.jid";
local xml = require "util.xml";

local started = false;
module:hook_global("server-started", function() started = true; end);

local function session(a)
	local bare = prosody.bare_sessions[a.user .. "@" .. a.host];
	return bare and bare.sessions[a.resource];
end

local commands = {
	status = function()
		return started and "Prosody " .. prosody.version .. " is started" or nil;
	end;
	register = function(a)
		local user = prep(a.user);
		if user and users.user_exists(user, a.host) then return nil, 409; end
		return user and users.create_user(user, a.password, a.host) and "ok";
	end;
	kick_session = function(a)
		local s = session(a);
		if s then s:close({ condition = "undefined-condition", text = a.reason }); end -- as its admin shell
		return s and "ok";
	end;
	send_stanza = function(a)
		local stanza = xml.parse(a.stanza);
		if not stanza then return nil; end
		stanza.attr.from, stanza.attr.to, stanza.attr.xmlns = a.from, a.to, nil;
		local _, host = jid.split(a.from);
		prosody.core_post_stanza(prosody.hosts[host], stanza, true);
		return "ok";
	end;
	-- docker starts it again.
	restart = function()
		module:add_timer(0.05, function() require "util.async".runner(function() prosody.shutdown("the lab"); end):run(true); end);
		return "ok";
	end;
	halt = function()
		require "util.signal".raise("SIGKILL");
	end;
	-- expire takes what is older than some seconds out of the archive of one account, as the
	-- daily job does.
	expire = function(a)
		local store = module:context(a.host):open_store("archive", "archive");
		return store:delete(a.user, { ["end"] = os.time() - a.age }) and "ok";
	end;
};

module:provides("http", {
	default_path = "/api";
	route = {
		["POST /*"] = function(event, name)
			local from = event.request.ip or event.request.conn:ip();
			local command = commands[name];
			if not from:match("^172%.31%.%d+%.9$") or not command then return 404; end
			local out, code = command(json.decode(event.request.body) or {});
			return out and json.encode(out) or code or 500;
		end;
	};
});

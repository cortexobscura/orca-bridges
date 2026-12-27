-- one line for each account of messages: service, enabled, connection, name. it
-- does not start messages. macos asks the person for the permission here.
on run
	if application id "com.apple.MobileSMS" is not running then error number 1000
	set out to ""
	tell application "Messages"
		repeat with one in every account
			set kind to "other"
			if service type of one is iMessage then set kind to "iMessage"
			if service type of one is SMS then set kind to "SMS"
			if service type of one is RCS then set kind to "RCS"
			set link to "not connected"
			if connection status of one is connected then set link to "connected"
			set isOn to "off"
			if enabled of one is true then set isOn to "on"
			set out to out & kind & tab & isOn & tab & link & tab & (description of one as text) & linefeed
		end repeat
	end tell
	return out
end run

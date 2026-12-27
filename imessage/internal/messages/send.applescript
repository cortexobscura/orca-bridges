-- sends one text to one chat, and only when all of this is right. the values
-- come as arguments and are never a part of this source.
on run argv
	set chatID to item 1 of argv
	set ownerAddress to item 2 of argv
	set messageText to item 3 of argv
	if application id "com.apple.MobileSMS" is not running then error number 1000
	tell application "Messages"
		set foundChats to every chat whose id is chatID
		if (count of foundChats) is not 1 then error number 1001
		set theChat to item 1 of foundChats
		considering case
			if (id of theChat as text) is not chatID then error number 1001
		end considering
		set theAccount to account of theChat
		if service type of theAccount is not iMessage then error number 1002
		if enabled of theAccount is not true then error number 1003
		if connection status of theAccount is not connected then error number 1004
		set thePeople to every participant of theChat
		if (count of thePeople) is not 1 then error number 1005
		set theHandle to handle of item 1 of thePeople as text
		if theHandle is not in {ownerAddress, "E:" & ownerAddress, "P:" & ownerAddress} then error number 1006
		my tellStart()
		send messageText to theChat
	end tell
end run

-- after this line, nobody can say any more that nothing was sent.
on tellStart()
	log "started"
end tellStart

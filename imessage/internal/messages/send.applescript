-- sends one text to one chat, and only when all of this is right. the values
-- come as json through stdin. they are never a part of this source, and nobody can
-- see them in the list of processes.
use framework "Foundation"
use scripting additions

on run
	set rawInput to current application's NSFileHandle's fileHandleWithStandardInput()'s readDataToEndOfFile()
	set theValues to current application's NSJSONSerialization's JSONObjectWithData:rawInput options:0 |error|:(missing value)
	if theValues is missing value then error number 1007
	set chatID to my valueOf(theValues, "chat")
	set ownerAddress to my valueOf(theValues, "owner")
	set messageText to my valueOf(theValues, "text")
	-- the app begins here.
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

-- a value that is not there, empty or no text must not go on as another text.
on valueOf(theValues, theName)
	set theValue to theValues's objectForKey:theName
	if theValue is missing value then error number 1007
	if not ((theValue's isKindOfClass:(current application's NSString)) as boolean) then error number 1007
	set theValue to theValue as text
	if theValue is "" then error number 1007
	return theValue
end valueOf

-- after this line, nobody can say any more that nothing was sent.
on tellStart()
	log "started"
end tellStart

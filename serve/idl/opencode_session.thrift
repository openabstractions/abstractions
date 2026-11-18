namespace go opencode.session
namespace javascript opencode.session

encoding json {
 escape="minimal"
 indent="2"
 map_keys="utf8-bytes"
 numbers="integer-decimal"
 opaque="verbatim"
 terminator="newline"
 duplicate_keys="refuse"
 depth_limit="64"
}
refusal {
 1: malformed(stage="grammar")
 2: bad_string(stage="grammar")
 3: number_spelling(stage="grammar")
 4: wrong_type(stage="grammar")
 5: depth_exceeded(stage="grammar")
 6: duplicate_key(stage="grammar")
 7: duplicate_field(stage="structure")
 8: unknown_field(stage="structure")
 9: missing_field(stage="structure")
 10: bad_enum(stage="structure")
 11: bad_value(stage="structure")
 12: trailing_bytes(stage="document")
}

enum ProjectOutcome {
 1: pending
 2: denied
 3: expired
 4: conflict
 5: approved_pending_close
 6: receipt_recorded
 7: unavailable
 8: granted
}(unknown="refuse")

struct ProjectRequest {
 1: required string request_key
 2: required string folder
 3: required string session_id
 4: required string message_id
}(document="true",unknown_fields="refuse",doc="Request data from the current native OpenCode job. The session owner fixes access to recursive Modify, captures the folder FileKey, and derives caller identity from native IPC. No request field grants access; the person's Allow does.")

struct ProjectReceipt {
 1: required ProjectOutcome outcome
 2: required string request_key
 3: required string receipt
 4: required string question_id
 5: required string message
}(unknown_fields="refuse",doc="The outcome of one folder request. granted: the person allowed it and the running box opens the folder at once; the box keeps it until the person removes it. approved_pending_close and receipt_recorded belong to the retired close-and-reopen flow and are never sent.")

struct ProjectCompletion {
 1: required string request_key
 2: required string session_id
 3: required string message_id
 4: required string part_id
 5: required string tool_call_id
 6: required string receipt
 7: required i64 completed_at
}(unknown_fields="refuse",doc="The installed plugin acknowledges only its matching committed completed tool part, with the actual PartID, SessionID, MessageID, ToolCallID and state.time.end Unix milliseconds supplied by the paired application's post-commit part event. The native owner durably retains this acknowledgement before replying. It establishes no idle or frozen claim and never stops work, changes grants or replays a prompt.")

service SessionProject {
 ProjectReceipt RequestProject(1:ProjectRequest request)
 ProjectReceipt AcknowledgeReceipt(1:ProjectCompletion completion)
}(wire_name="openabstractions.opencode/session-project@2",doc="Private leaf hosted by OA's OpenCode launcher, using generated framing and shared native identity transport. Every call requires current account/program/job PID+start proof. RequestProject asks the person box.folder.change; on Allow the launcher checks the exact folder FileKey and gives the running box the folder. AcknowledgeReceipt belongs to the retired close-and-reopen flow and replies unavailable.")

enum MessagesOutcome {
 1: answered
 2: not_connected
 3: connect_pending
 4: refused
 5: unavailable
}(unknown="refuse",reader="act",doc="answered: the requested operation succeeded. A successful Call returns the helper's MCP tool result. not_connected: the fixed helper is not enrolled. connect_pending: a connection question waits. refused: the requested operation is outside the listener's scope. unavailable: the helper or the operation could not complete; message says why.")

struct MessagesCall {
 1: required string chat_id(length="1..256",pattern="no_control")
 2: required string chat_title(length="0..800",pattern="no_control")
 3: required string adapter_key(length="0..64",pattern="ascii_name")
 4: required string tool(length="1..64",pattern="ascii_name")
 5: required json arguments(length="2..262144")
}(unknown_fields="refuse",doc="One messaging tool call from an already opened OpenCode chat in the box. chat_id names that vendor chat. adapter_key correlates the live helper returned by Open. chat_title remains readable for compatibility. arguments is the tool's JSON object. The runtime derives launch authority from native proof.")

struct MessagesReply {
 1: required MessagesOutcome outcome
 2: required json result(length="2..983040")
 3: required string message(length="0..1024",pattern="no_control")
}(unknown_fields="grant",doc="An answered Call holds the helper's MCP tool result. An answered Open holds the private adapter_key for the verified host's exact helper, used only for this transport. Other outcomes and operations keep result {}.")

struct RetainedChat {
 1: required string vendor_chat(length="1..128",pattern="no_control")
 2: required string title(length="0..256")
}(unknown_fields="refuse",doc="One vendor chat in the proven box's roster, with its untrusted display title.")

enum RetainChatsOutcome {
 1: page
 2: forbidden
 3: unavailable
 4: invalid
 5: exhausted
 6: unknown
}(unknown="refuse",reader="act")

struct RetainChatsResult {
 1: required RetainChatsOutcome outcome
 2: required i64 retained(range="0..512")
 3: required i64 retired(range="0..512")
}(unknown_fields="grant",doc="page reports the boxed roster size and the number of chats retired by this call.")

service SessionMessages {
 MessagesReply Connect(1:bool ask)(idempotent="true",doc="Read-only report of whether OpenCode's messaging helper is enrolled. The ask field is kept for compatible decoding. result is {}.")
 MessagesReply Call(1:MessagesCall call)(idempotent="false",doc="Runs one allowlisted messaging tool on the already-open helper for the same proven box and vendor chat. First use follows the person's message permission through Asks. The call ends when the caller ends it.")
 MessagesReply End(1:string chat_id(length="1..256",pattern="no_control"))(idempotent="true",doc="Ends the chat's helper, when the chat is deleted or the plugin closes it. A chat with no helper answers answered.")
 MessagesReply Open(1:string vendor_chat(length="1..128",pattern="no_control"))(idempotent="true",doc="Opens the one fixed kept helper for this vendor chat. The runtime derives the box and session from the peer, and starts the helper outside the box in its own job with an exact launch receipt.")
 RetainChatsResult RetainChats(1:list<RetainedChat> chats(length="0..512"),2:bool complete)(idempotent="true",doc="Reconciles the proven caller's own boxed roster under application.message_retain. A complete set retires absent chats and settles their queued messages as receiver_gone.")
}(wire_name="openabstractions.opencode/session-messages@1",doc="Private runtime-owned listener for boxed OpenCode. Every call requires this account, the verified installed OpenCode image, the box's AppContainer SID and current job membership. The runtime resolves the fixed kept helper, owns the helper job and receipt, and carries messaging operations for the opened vendor chat.")

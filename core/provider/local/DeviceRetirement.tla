---- MODULE DeviceRetirement ----
\* One Space, one approved Device and the owner's process, which admits the
\* Device's peers and retires it. Once the Device's record says retired, none of
\* its peers may take part in the Space, whatever was in flight.
\*
\* Each s in Storage is a storage peer of the Device, joining under an approval
\* of its own: a Device that lost its storage is approved again and joins with a
\* new one. The session peer is the same each time. Admit (core/sobject/invite)
\* enrolls the session, then the storage peer, and each goes through addInvitee
\* under replicaAuth. addInvitee records the storage peer in the account
\* settings and then adds it to the Space, in two commits. RevokeSpaceDevice
\* holds the same lock while it revokes the invites and removes the peers.
\* RetireDevice marks the record after the lock is released. A crash can end
\* either between any two commits.
\*
\* UnlinkDevice takes the same steps for every Space and marks no record. The
\* model leaves out a Device that joined before its storage peers were recorded,
\* whose peers come from the config claims, and a new approval while a
\* retirement runs or after it, which is the owner letting the Device back in.
EXTENDS Naturals
CONSTANTS Storage, Session, MaxCrashes
VARIABLES invite, join, lock, recorded, members, retire, retired, crashes
vars == <<invite, join, lock, recorded, members, retire, retired, crashes>>

Init ==
 /\ invite = [s \in Storage |-> "none"] /\ join = [s \in Storage |-> "idle"]
 /\ lock = "free" /\ recorded = {} /\ members = {}
 /\ retire = "idle" /\ retired = FALSE /\ crashes = 0

Approve(s) ==
 /\ invite[s] = "none" /\ retire = "idle" /\ ~retired
 /\ invite' = [invite EXCEPT ![s] = "live"]
 /\ UNCHANGED <<join, lock, recorded, members, retire, retired, crashes>>
\* The owner validates the invite before it enrolls anyone.
Validate(s) ==
 /\ join[s] = "idle" /\ invite[s] = "live"
 /\ join' = [join EXCEPT ![s] = "session"]
 /\ UNCHANGED <<invite, lock, recorded, members, retire, retired, crashes>>
\* addInvitee refuses an invite revoked since Validate.
Refuse(s) ==
 /\ join[s] \in {"session", "storage"} /\ lock = "free" /\ invite[s] = "revoked"
 /\ join' = [join EXCEPT ![s] = "refused"]
 /\ UNCHANGED <<invite, lock, recorded, members, retire, retired, crashes>>
EnrollSession(s) ==
 /\ join[s] = "session" /\ lock = "free"
 /\ invite[s] = "live"
 /\ members' = members \cup {Session} /\ join' = [join EXCEPT ![s] = "storage"]
 /\ UNCHANGED <<invite, lock, recorded, retire, retired, crashes>>
RecordStorage(s) ==
 /\ join[s] = "storage" /\ lock = "free" /\ invite[s] = "live"
 /\ lock' = "join" /\ recorded' = recorded \cup {s}
 /\ join' = [join EXCEPT ![s] = "add"]
 /\ UNCHANGED <<invite, members, retire, retired, crashes>>
AddStorage(s) ==
 /\ join[s] = "add" /\ lock' = "free"
 /\ members' = members \cup {s} /\ join' = [join EXCEPT ![s] = "done"]
 /\ UNCHANGED <<invite, recorded, retire, retired, crashes>>

\* RetireDevice may run at any time, also again after it failed partway.
StartRetire ==
 /\ retire = "idle" /\ ~retired
 /\ lock = "free"
 /\ lock' = "retire" /\ retire' = "revoke"
 /\ UNCHANGED <<invite, join, recorded, members, retired, crashes>>
RevokeInvite(s) ==
 /\ retire = "revoke" /\ invite[s] = "live"
 /\ invite' = [invite EXCEPT ![s] = "revoked"]
 /\ UNCHANGED <<join, lock, recorded, members, retire, retired, crashes>>
RemovePeers ==
 /\ retire = "revoke" /\ \A s \in Storage : invite[s] # "live"
 /\ members' = members \ ({Session} \cup recorded)
 /\ lock' = "free" /\ retire' = "mark"
 /\ UNCHANGED <<invite, join, recorded, retired, crashes>>
MarkRetired ==
 /\ retire = "mark" /\ retire' = "idle" /\ retired' = TRUE
 /\ UNCHANGED <<invite, join, lock, recorded, members, crashes>>

\* The owner's process ends. A Device that was joining asks again.
Crash ==
 /\ crashes < MaxCrashes /\ crashes' = crashes + 1
 /\ join' = [s \in Storage |-> IF join[s] \in {"done", "refused"} THEN join[s] ELSE "idle"]
 /\ lock' = "free" /\ retire' = "idle"
 /\ UNCHANGED <<invite, recorded, members, retired>>
Done ==
 /\ retired /\ \A s \in Storage : join[s] \in {"idle", "done", "refused"}
 /\ UNCHANGED vars

Next ==
 \/ \E s \in Storage : Approve(s) \/ Validate(s) \/ Refuse(s) \/ EnrollSession(s)
      \/ RecordStorage(s) \/ AddStorage(s) \/ RevokeInvite(s)
 \/ StartRetire \/ RemovePeers \/ MarkRetired \/ Crash \/ Done
Spec == Init /\ [][Next]_vars

\* A retired Device has no peer in the Space.
RetiredIsGone == retired => members = {}
\* No storage peer has access that the account settings do not record.
AccessIsRecorded == members \cap Storage \subseteq recorded
====

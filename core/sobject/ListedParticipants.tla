---- MODULE ListedParticipants ----
\* One Space of the list and one of its members, whose link this device holds.
\* The member's removal must end the link, although no mount of the Space may
\* ever finish again. The Space can restart at any time: its mount ends, and the
\* watch mounts it again.
\*
\* config is what the Space says: whether the member may read it. mounted says
\* that the watch holds the Space's live state. held is what the watch last
\* read: "none" before the first read and after a failed mount, else whether the
\* member may read. An answer comes from the live state while the Space is
\* mounted, and from held otherwise. What a restart left in held expires
\* (listedRemountWait), which stands for every Space of the list: none can keep
\* a removed member admitted by never answering. A report makes the transport ask again for
\* the link it holds, and closes the link on a refusal.
\*
\* A new dial that is refused waits until every listed Space was read or failed,
\* and asks again. A recheck never waits. The model leaves out that wait and its
\* bound (AwaitParticipant), and a Space that leaves the list: the list change
\* reports, and an object off the list is not asked.
EXTENDS Naturals
CONSTANTS MaxRestarts
VARIABLES config, mounted, held, report, link, restarts, failed, expired, wasRead, wrongClose
vars == <<config, mounted, held, report, link, restarts, failed, expired, wasRead, wrongClose>>

Init ==
 /\ config = "reader" /\ mounted = FALSE /\ held = "none" /\ report = FALSE
 /\ link = "none" /\ restarts = 0 /\ failed = FALSE /\ expired = FALSE
 /\ wasRead = FALSE /\ wrongClose = FALSE

Answer == IF mounted THEN config ELSE held

\* The watch mounts the Space, reads its config and reports.
Mount ==
 /\ ~mounted /\ ~failed /\ mounted' = TRUE /\ held' = config /\ report' = TRUE
 /\ expired' = FALSE /\ wasRead' = (wasRead \/ config = "reader")
 /\ UNCHANGED <<config, link, restarts, failed, wrongClose>>
\* The mount fails for good. The Space then admits nobody.
Fail ==
 /\ ~mounted /\ ~failed /\ failed' = TRUE /\ held' = "none" /\ report' = TRUE
 /\ UNCHANGED <<config, mounted, link, restarts, expired, wasRead, wrongClose>>
\* The mount ends. The watch keeps what it read last.
Restart ==
 /\ mounted /\ restarts < MaxRestarts /\ restarts' = restarts + 1
 /\ mounted' = FALSE 
 /\ UNCHANGED <<config, held, report, link, failed, expired, wasRead, wrongClose>>
\* What the last mount read expires while no mount is live.
Expire ==
 /\ ~mounted /\ ~failed /\ held # "none" /\ held' = "none" /\ expired' = TRUE /\ report' = TRUE
 /\ UNCHANGED <<config, mounted, link, restarts, failed, wasRead, wrongClose>>
\* The owner removes the member, whether or not the Space is mounted here. The
\* watch sees it at once in a mounted Space, and at the next mount otherwise.
Remove ==
 /\ config = "reader" /\ config' = "removed"
 /\ held' = (IF mounted THEN "removed" ELSE held) /\ report' = (report \/ mounted)
 /\ UNCHANGED <<mounted, link, restarts, failed, expired, wasRead, wrongClose>>

\* The member dials. The link opens only on an admission.
Dial ==
 /\ link = "none" /\ Answer = "reader" /\ link' = "open"
 /\ UNCHANGED <<config, mounted, held, report, restarts, failed, expired, wasRead, wrongClose>>
\* The transport answers a report.
Recheck ==
 /\ report /\ report' = FALSE
 /\ link' = IF Answer = "reader" THEN link ELSE "none"
 /\ wrongClose' = (wrongClose \/ (link = "open" /\ Answer # "reader" /\ config = "reader" /\ ~failed /\ ~expired))
 /\ UNCHANGED <<config, mounted, held, restarts, failed, expired, wasRead>>

Next == Mount \/ Fail \/ Restart \/ Expire \/ Remove \/ Dial \/ Recheck
\* No fairness for Mount: a mount may stay pending for good.
Spec == Init /\ [][Next]_vars /\ WF_vars(Expire) /\ WF_vars(Recheck)

\* No link opens before the watch read a config that admits the member.
OnlyRead == link = "open" => wasRead
\* A restart closes no link of a member, unless the next mount takes too long.
KeepsMembers == ~wrongClose
\* A removed member loses the link for good, also when no mount ever finishes.
RemovedLeaves == (config = "removed" \/ failed) ~> [](link = "none")
====

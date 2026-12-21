--------------------------- MODULE PunchFreePages ---------------------------
\* One page of a WAL database file, and a punch that drops its blocks while it
\* is a free leaf. hist is the commits: "W" writes the page live, "F" frees it
\* and "N" leaves it alone. The log holds the frames of commits after base, the
\* file holds the page as commit file wrote it, 0 for a hole, and back is the
\* last commit the checkpointer copied. A reader keeps the snapshot of one
\* commit, 0 for none, and reads the page from the log when a frame of it is
\* there and from the file otherwise. A power loss keeps the commits up to dur
\* and maybe later ones, and any page write or punch after the file's last
\* sync may be lost. A punch takes the writer turn, checks, and punches in a
\* later step. PunchUncopied is the defect of punching beside an uncopied log,
\* and PunchUnlocked that of letting a commit land between check and punch.
EXTENDS Naturals, Sequences
CONSTANTS Readers, MaxCommits
VARIABLES hist, base, back, file, synced, dur, snap, checked
vars == <<hist, base, back, file, synced, dur, snap, checked>>
PunchUncopied == FALSE
PunchUnlocked == FALSE
Now == Len(hist)
Max(S) == CHOOSE x \in S : \A y \in S : y <= x
Min(S) == CHOOSE x \in S : \A y \in S : x <= y
LastWrite(v) == Max({0} \cup {i \in 1..v : hist[i] = "W"})
LastFree(v) == Max({0} \cup {i \in 1..v : hist[i] = "F"})
Live(v) == LastWrite(v) > LastFree(v)
ReadsRight(v) == Live(v) => LastWrite(v) > base \/ file = LastWrite(v)
Init == /\ hist = <<"W">> /\ base = 1 /\ back = 1 /\ file = 1 /\ synced = {1}
        /\ dur = 1 /\ snap = [r \in Readers |-> 0] /\ checked = FALSE
Commit(k) == /\ Now < MaxCommits
             /\ ~checked \/ PunchUnlocked
             /\ k = "F" => Live(Now)
             /\ hist' = Append(hist, k)
             /\ UNCHANGED <<base, back, file, synced, dur, snap, checked>>
Begin(r) == snap[r] = 0 /\ snap' = [snap EXCEPT ![r] = Now]
            /\ UNCHANGED <<hist, base, back, file, synced, dur, checked>>
End(r) == snap[r] # 0 /\ snap' = [snap EXCEPT ![r] = 0]
          /\ UNCHANGED <<hist, base, back, file, synced, dur, checked>>
\* A pass syncs the log, copies up to the oldest snapshot, and syncs the file
\* only when it copied the whole log.
Pass == LET to == Min({Now} \cup {snap[r] : r \in {q \in Readers : snap[q] # 0}})
            copied == IF LastWrite(to) > back THEN LastWrite(to) ELSE file
        IN /\ to > back
           /\ back' = to /\ dur' = Max({dur, Now}) /\ file' = copied
           /\ synced' = IF to = Now THEN {copied} ELSE synced \cup {copied}
           /\ UNCHANGED <<hist, base, snap, checked>>
\* The next writer rewinds a fully copied log no older reader uses.
Reset == /\ back = Now /\ base < Now
         /\ \A r \in Readers : snap[r] \in {0, Now}
         /\ base' = Now
         /\ UNCHANGED <<hist, back, file, synced, dur, snap, checked>>
Check == /\ ~checked /\ ~Live(Now) /\ (back = Now \/ PunchUncopied)
         /\ checked' = TRUE
         /\ UNCHANGED <<hist, base, back, file, synced, dur, snap>>
Punch == /\ checked /\ checked' = FALSE
         /\ file' = 0 /\ synced' = synced \cup {0}
         /\ UNCHANGED <<hist, base, back, dur, snap>>
Crash == \E v \in dur..Now, f \in synced :
           /\ hist' = SubSeq(hist, 1, v) /\ file' = f /\ synced' = {f}
           /\ back' = base /\ dur' = v
           /\ snap' = [r \in Readers |-> 0] /\ checked' = FALSE
           /\ UNCHANGED base
Next == \/ \E k \in {"W", "F", "N"} : Commit(k)
        \/ \E r \in Readers : Begin(r) \/ End(r)
        \/ Pass \/ Reset \/ Check \/ Punch \/ Crash
Spec == Init /\ [][Next]_vars
\* Every open snapshot, and a new one, reads the live page as last written.
LivePageKept == /\ ReadsRight(Now)
                /\ \A r \in Readers : snap[r] # 0 => ReadsRight(snap[r])
=============================================================================

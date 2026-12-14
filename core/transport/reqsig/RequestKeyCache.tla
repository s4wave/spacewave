---- MODULE RequestKeyCache ----
EXTENDS Naturals
(* reqsig.go KeyCache and client.go SignedHTTPClient.Do: send-on-miss request
   keys. A post-quantum peer ID hashes the peer's key bundle and embeds no
   key, so the server resolves the signing key from a header bundle, from its
   in-memory cache, or not at all. A header key verifies its own request and is
   never cached. The cache fills only from a signed upload, after the bundle
   hashes to the peer ID and the upload's signature verifies under it, so only
   the rate-limited upload route can evict an entry. A new client
   sends no key headers; on 401 peer_key_required it uploads its bundle through
   a signed request, signs again and retries once. An Ed25519 peer ID embeds
   its key and never touches the cache. Entries can vanish at any time by
   eviction or restart. *)
\* Hash ids "ic" (the honest client) and "ia" (the attacker's own), identity
\* id "ie"; signing keys "kc", "ka" and "ke" own them.
Ids == {"ic", "ia", "ie"}
HashIds == {"ic", "ia"}
Keys == {"kc", "ka", "ke"}
Owner == [i \in Ids |-> CASE i = "ic" -> "kc" [] i = "ia" -> "ka" [] OTHER -> "ke"]
None == "none"

\* cache: the key cached for each id, or None.
\* accepted: the <<id, signing key>> pairs the server authenticated.
\* phase, sends, uploads: the honest client's request and its attempts.
\* evicted: an entry vanished after the client's upload.
\* filled: the ids an accepted upload ever cached.
VARIABLES cache, accepted, phase, sends, uploads, evicted, filled
vars == <<cache, accepted, phase, sends, uploads, evicted, filled>>

TypeOK ==
  /\ cache \in [Ids -> Keys \cup {None}]
  /\ accepted \subseteq (Ids \X Keys)
  /\ phase \in {"idle", "needkey", "uploaded", "done", "failed"}
  /\ sends \in 0..3 /\ uploads \in 0..3
  /\ evicted \in BOOLEAN
  /\ filled \subseteq Ids

Init ==
  /\ cache = [i \in Ids |-> None]
  /\ accepted = {}
  /\ phase = "idle" /\ sends = 0 /\ uploads = 0 /\ evicted = FALSE
  /\ filled = {}

\* Resolve the key of a request from id signed by sk carrying header key hk,
\* or None for a header-less request. Returns the verifying key or None.
Resolve(id, hk) ==
  IF id \notin HashIds THEN (IF hk \in {None, Owner[id]} THEN Owner[id] ELSE None)
  ELSE IF hk # None THEN (IF Owner[id] = hk THEN hk ELSE None)
  ELSE cache[id]

\* The cache after the server accepts a request carrying header key hk: a
\* header key is not cached.
CacheAfter(id, hk) == cache

\* Serve a request: authenticate it when its signature verifies under the
\* resolved key.
Serve(id, sk, hk) ==
  /\ IF Resolve(id, hk) = sk
     THEN /\ accepted' = accepted \cup {<<id, sk>>}
          /\ cache' = CacheAfter(id, hk)
     ELSE UNCHANGED <<accepted, cache>>
  /\ UNCHANGED filled

\* Accept an upload of a bundle of key bk for id, signed by sk: the bundle must
\* hash to id and verify the upload's own signature.
Upload(id, sk, bk) ==
  IF id \in HashIds /\ Owner[id] = bk /\ sk = bk
  THEN /\ cache' = [cache EXCEPT ![id] = bk]
       /\ filled' = filled \cup {id}
  ELSE UNCHANGED <<cache, filled>>

\* The honest client sends without key headers.
ClientSend ==
  /\ phase = "idle"
  /\ sends' = sends + 1
  /\ Serve("ic", "kc", None)
  /\ phase' = IF cache["ic"] = "kc" THEN "done" ELSE "needkey"
  /\ UNCHANGED <<uploads, evicted>>

\* On peer_key_required the client uploads its bundle.
ClientUpload ==
  /\ phase = "needkey"
  /\ uploads' = uploads + 1
  /\ Upload("ic", "kc", "kc")
  /\ phase' = "uploaded"
  /\ evicted' = FALSE
  /\ UNCHANGED <<accepted, sends>>

\* The client signs again and retries once; a second miss fails the request.
ClientRetry ==
  /\ phase = "uploaded"
  /\ sends' = sends + 1
  /\ Serve("ic", "kc", None)
  /\ phase' = IF cache["ic"] = "kc" THEN "done" ELSE "failed"
  /\ UNCHANGED <<uploads, evicted>>

\* An older client sends its bundle in a header.
OldClientSend ==
  /\ Serve("ic", "kc", "kc")
  /\ UNCHANGED <<phase, sends, uploads, evicted>>

\* An Ed25519 client sends, with or without a matching key header; its id
\* embeds its key.
IdentitySend ==
  /\ \E hk \in {None, "ke"} : Serve("ie", "ke", hk)
  /\ UNCHANGED <<phase, sends, uploads, evicted>>

\* The attacker signs with its own key under any id and header key.
AttackSend ==
  /\ \E id \in Ids, hk \in Keys \cup {None} : Serve(id, "ka", hk)
  /\ UNCHANGED <<phase, sends, uploads, evicted>>

\* The attacker uploads any bundle under any id.
AttackUpload ==
  /\ \E id \in Ids, bk \in Keys : Upload(id, "ka", bk)
  /\ UNCHANGED <<accepted, phase, sends, uploads, evicted>>

\* An entry is evicted, or the server restarts and loses them all.
Evict ==
  /\ \E id \in HashIds :
       /\ cache[id] # None
       /\ cache' = [cache EXCEPT ![id] = None]
       /\ evicted' = (evicted \/ (id = "ic" /\ phase = "uploaded"))
  /\ UNCHANGED <<accepted, phase, sends, uploads, filled>>

Restart ==
  /\ cache' = [i \in Ids |-> None]
  /\ evicted' = (evicted \/ phase = "uploaded")
  /\ UNCHANGED <<accepted, phase, sends, uploads, filled>>

Next ==
  \/ ClientSend \/ ClientUpload \/ ClientRetry
  \/ OldClientSend \/ IdentitySend
  \/ AttackSend \/ AttackUpload
  \/ Evict \/ Restart

Spec == Init /\ [][Next]_vars

\* Every cached key is the key its id commits to.
CacheSound == \A i \in Ids : cache[i] \in {None, Owner[i]}

\* The server authenticates a request only under the key its id commits to.
NoForgery == \A p \in accepted : p[2] = Owner[p[1]]

\* An identity id never enters the cache.
IdentityNeverCached == cache["ie"] = None

\* A request costs at most two sends and one upload. Out of scope: the
\* client's resends after 429 rate limits, which client.go bounds
\* separately, and a refused upload, which ends the request with its error.
Bounded == sends <= 2 /\ uploads <= 1

\* Only an accepted upload puts a key in the cache.
OnlyUploadsFill == \A i \in Ids : cache[i] # None => i \in filled

\* A request fails only when its key vanished between upload and retry.
FailOnlyAfterEviction == phase = "failed" => evicted
====

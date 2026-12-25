---
title: Link Devices
section: devices
order: 1
summary: Connect another browser or the desktop app to the same account and Spaces.
---

Link a second browser or desktop app to open the same Spaces on both devices.
Each browser or app gets its own sign-in session, so you can remove one later
without signing out of the others.

Before granting access, compare the emoji on both screens. Approve the
connection only if they match.

## Link with a code

1. On the client that has the account, choose **Link a device** from Home or
   settings.
2. Choose **Generate code for another device**.
3. Open Spacewave in the other browser or in the desktop app. From Home, choose
   **Enter a device pairing code** and enter the 8-character code. If that
   client already has an account, choose **Link a device** first. You can also
   open the pairing link instead.
4. Compare the emoji on both clients and confirm that they match.

If the emoji differ, reject the connection and start again. Codes expire. The
client that made the code can make a new one.

## When both clients already have accounts

If the client entering the code already has an account, you can choose one of
four outcomes:

- sign in to the first account on the second client;
- sign in to the second account on the first client;
- merge the first account into the second;
- merge the second account into the first.

Both clients show which accounts and machines are involved before you confirm.

Signing in keeps the two accounts separate. Merging moves the Spaces and
sessions of one account into the other. The account you merge into keeps its
identity, settings, and storage, whether local or Cloud. Space IDs and sharing
with other people stay the same.

If you lack permission or the account has reached its session limit, Spacewave
stops the merge and explains what to fix. The source account's data remains
available while you resolve the problem and try again.

Other sessions pick up the merge when they reconnect. If you merged two local
accounts, reconnect those sessions before merging the destination account
again.

## Link with a QR code

1. On the first client, choose **Show QR code**.
2. On the other client, scan the code or open its pairing link.
3. Send the other client's answer back to the first client.
4. Compare and confirm the emoji on both clients.

This method connects the two clients directly. It works for local and Cloud
accounts. A Cloud account still contacts Spacewave Cloud to approve the new
session.

## After connecting

When you see **Account connected**, you can use your account on the new
device. For a local account, Spacewave still needs to copy the files in each Space.

Keep the device you're copying from online until the transfer finishes. The
status shows your progress and any interruptions. If that device goes
offline, copying resumes when it reconnects.

Once the transfer finishes, you can open the files on the new device even
when the original device is offline.

From then on, changes and new Spaces sync through the account.

## Remove a device

1. Choose your account name at the bottom left, then **Security**.
2. Under **Devices**, choose **Unlink** next to the device. For a Cloud
   account, choose **Log out**.

The device stops syncing and loses future access. It keeps the files it
already has.

You can link two browsers without installing anything. The desktop download
page has builds for macOS, Windows, and Linux, with instructions for each.

Linking a device to your account is different from adding a managed device to a
Space. A managed device is a machine or agent that Spacewave operates for you.
Use the **Add Device** flow in a Space for that.

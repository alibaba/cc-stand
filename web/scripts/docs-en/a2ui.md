# A2UI cards in chat

Ask your Stand, “Make a dinner poll with Friday and Saturday as options. Show me my choice after I submit.” Fill in the card in the chat or continue in the floating window. If a component can’t load, you can still read the author’s summary.

## Minimize and full screen {#最小化与全屏}

Select the minus icon on a card to minimize it above the message input. Multiple cards share one row. Select a title to restore the card in its original message, or use the full screen button to open it directly.

In full screen, a standalone app fills the window. The toolbar in the upper right hides automatically. Hover over or tap the short line to show it again. Select the minus icon to minimize the card, or exit full screen to return to the previous view.

Switching views preserves drafts and the running app. Reloading the page restores only what the app saved.

## Drafts and responses {#填写后能找回什么}

- **Before you submit**, refresh in the same client to resume your draft. Choose **清除草稿** (Clear draft) to restore the defaults. If the question changes, compare your old draft and confirm your choice again. Drafts exclude hidden inputs.
- **After you submit**, the original card shows the question, your answer and the submission time. If the author changes “Saturday” to “Saturday evening,” your response still says “Saturday.” Later updates appear under **最新进展** (Latest progress).
- **To collect new responses**, create a new card. Each person can submit a one-time form once. Deleting a card or starting a new session with its Stand removes the corresponding cards and responses.

Editing a draft saves it locally. Actions such as previews and calculations can send your values to the original handler when data sharing is enabled. **已提交** (Submitted) confirms receipt. Check the handler’s reply for the outcome.

## Create a form from the terminal {#在终端创建一张表}

Specify `--stand-id` or `--subscription-id` when creating a card yourself. During a Stand turn, omit the target to use the current chat. Run `cc-stand ui catalog` for components and examples. Running `cc-stand ui` alone opens the terminal interface.

```sh
cc-stand ui emit --stand-id "$stand_id" --summary 'Dinner poll' --submit-actions confirm --stdin <<'JSON'
{
  "version": "1.0",
  "createSurface": {
    "surfaceId": "schedule", "catalogId": "cc-stand",
    "sendDataModel": true, "dataModel": {"days": []},
    "components": [
      {"id": "root", "component": "Column", "children": ["day", "ok"]},
      {"id": "day", "component": "ChoicePicker", "label": "Which day works for you?",
       "variant": "mutuallyExclusive", "value": {"@path": "/days"},
       "options": [{"label": "Friday", "value": "fri"}, {"label": "Saturday", "value": "sat"}]},
      {"id": "ok", "component": "Button", "child": "label", "action": {"event": {"name": "confirm"}}},
      {"id": "label", "component": "Text", "text": "Submit"}
    ]
  }
}
JSON
```

You choose the card’s `surfaceId`. The receipt gives you the unique `instance_id` for this card and its current `version`. Use `--submit-actions` to specify which actions finish a form. This requires `sendDataModel: true`. Omit the flag for progress displays or cards that allow repeated actions.

## Embed an HTML app {#内嵌-html-应用}

Ask a Stand to put a clickable HTML counter in the conversation, or publish this example. Clicking +1 changes only the number inside the sandbox. Reloading resets it to zero.

```sh
cc-stand ui emit --stand-id "$stand_id" --summary 'Score' --stdin <<'JSON'
{
  "version": "1.0",
  "createSurface": {
    "surfaceId": "score",
    "catalogId": "cc-stand",
    "components": [
      {
        "id": "root",
        "component": "McpApp",
        "@catalogId": "https://a2ui.org/specification/v1_0/catalogs/mcp/catalog.json",
        "title": "Score",
        "htmlContent": "<!doctype html><meta charset=utf-8><style>button{font:24px system-ui;padding:12px 24px}</style><button>+1</button> <output>0</output><script>const out=document.querySelector('output');document.querySelector('button').onclick=()=>out.value=Number(out.value)+1</script>"
      }
    ]
  }
}
JSON
```

- Combine an app with native controls in a Column. To resume a draft, bind an app key to a native input with `data.paths` and submit using the form button. See [McpApp data binding](https://a2ui.org/guides/mcp-apps-in-a2ui/).
- Scripts run without access to the console, cookies, browser storage, or host tools. For a service, use the same explicit origin in `csp.connectDomains` and `csp.resourceDomains` as needed, for example `["http://127.0.0.1:14321"]`. Check the address before choosing **运行应用** (Run app). Loopback refers to the computer displaying the console.
- Only self-contained apps can be shared. Guests confirm before running and can read the entire HTML and scripts. Keep secrets and private data out. Bind only visible inputs and revoke the invitation before replacing the app.

## Update a card {#更新原卡}

Run `cc-stand ui list --stand-id "$stand_id"` and set `id` and `version` to the card’s instance ID and current version. This example updates the summary and button label.

```sh
cc-stand ui emit --instance-id "$id" --version "$version" --summary 'Saturday dinner confirmed' --stdin <<'JSON'
{"version":"1.0","updateComponents":{"surfaceId":"schedule","components":[{"id":"label","component":"Text","text":"Confirm attendance"}]}}
JSON
```

For a version conflict, read the latest card with `cc-stand ui get --instance-id "$id"`. To retry after a network failure, use the same `--operation-id` and input from the first attempt. Each message in a batch takes effect independently. Earlier successful updates remain in place.

## Share a card {#分享一张卡片}

1. [Enable the sharing port](./deployment.md#a2ui-分享端口). Both people need a version of cc-stand that supports invitations.
2. Choose **分享** (Share) on the card. Edit the message above the read-only link, or clear it to copy just the link. The first click on **复制邀请** (Copy invitation) activates the link. Your edits apply only to this copy. The title and existing link stay the same.
3. Anyone with the link and network access can participate. Invitations do not verify DingTalk identities. Check what you share and keep other people’s answers out of public summaries and updates.
4. Choose **撤销邀请** (Revoke invitation) on the original card to disable all copies of the link. Responses already received stay on file. Sharing again creates a new invitation.

From the CLI, preview the card first, then confirm the version and all public paths. The last command revokes the invitation.

```sh
cc-stand ui share --instance-id "$id"
cc-stand ui share --instance-id "$id" --version 1 --public-paths '["/days"]'
cc-stand ui unshare --instance-id "$id"
```

## Open an invitation {#收到邀请}

- **In cc-stand**, open the chat and check the source before filling in the card inside the message. Choose **更多** (More) to open the card separately, copy the invitation or leave and stop syncing.
- **In DingTalk on desktop**, follow the link and choose **已有客户端，打开邀请** (Open in the installed app). The landing page keeps the form private. If you need the client, install it and return to the link. If the app doesn’t launch, paste the entire link, including everything after `#`, into a chat composer in cc-stand. Choose **打开邀请** (Open invitation) without sending the message.
- **After responding**, choose **转发这张表** (Forward this form) to keep the original host as the recipient. Choose **我也发起一个** (Start my own) for a blank form and select your own Stand or subscription to collect responses.

Return to the same client to see your response. Clearing site data, switching devices or using a replacement invitation can make you appear as a new participant. Revoking a link leaves local drafts intact.

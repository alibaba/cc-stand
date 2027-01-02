# A2UI cards in chat

Ask your Stand, “Make a dinner poll with Friday and Saturday as options. Show me my choice after I submit.” Fill in the card in the chat or continue in the floating window. If a component can’t load, you can still read the author’s summary.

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

## Update a card {#更新原卡}

Run `cc-stand ui list --stand-id "$stand_id"` and set `id` and `version` to the card’s instance ID and current version. This example updates the summary and button label.

```sh
cc-stand ui emit --instance-id "$id" --version "$version" --summary 'Saturday dinner confirmed' --stdin <<'JSON'
{"version":"1.0","updateComponents":{"surfaceId":"schedule","components":[{"id":"label","component":"Text","text":"Confirm attendance"}]}}
JSON
```

For a version conflict, read the latest card with `cc-stand ui get --instance-id "$id"`. To retry after a network failure, use the same `--operation-id` and input from the first attempt. Each message in a batch takes effect independently. Earlier successful updates remain in place.

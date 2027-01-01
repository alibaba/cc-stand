#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
root=Path(os.environ['CC_STAND_FIXTURE'])
args=sys.argv[1:]
assert not any('xoxp' in arg or '--token' in arg for arg in args)
assert '--skip-update' in args
assert not os.getenv('SLACK_BOT_TOKEN') and not os.getenv('CC_STAND_SLACK_USER_TOKEN')
if args[0]=='auth':
    print('fixture (T12345678)')
    sys.exit(0)
assert args[0]=='api'
session=os.environ['SLACK_USER_TOKEN']
teams={'xoxp-fixture':'T12345678', 'xoxp-alpine':'T_A', 'xoxp-bay':'T_B', 'xoxe.xoxp-alpine':'T_A'}
if session not in teams:sys.exit(1)
team=teams[session]
method=args[1]
with (root/'slack.log').open('a') as f:
    print(' '.join(args),file=f)
def emit(**d):
    if (root/'event-base').exists():
        base = int((root/'event-base').read_text()) // 1000
        for msg in d.get('messages', []):
            for key in ('ts', 'thread_ts'):
                seconds, _, fraction = msg.get(key, '0').partition('.')
                if 1700000000 <= int(seconds) < 1700000100:
                    msg[key] = f'{base + int(seconds) - 1700000000}.{fraction}'
    if (root/'headers').exists():
        print('HTTP/2 200\r\nx-OAuth-Scopes: im:read, im:write, files:write\r\nNEL: {"ok":false,"report_to":"x"}\r\n')
    print(json.dumps({'ok':True,**d}))
    sys.exit(0)
if method=='auth.test':
    emit(user_id='UOWNER',team_id=team,user='owner',team={'T12345678':'fixture','T_A':'Alpine','T_B':'Bay'}[team])
if method=='conversations.members': emit(members=['UOWNER','UPEER'])
if method=='users.info':
    if 'user=UOWNER' in args: emit(user=dict(id='UOWNER',name='owner'))
    assert args[args.index('--method')+1]=='GET'
    if 'user=UPEER' in args: emit(user=dict(id='UPEER',profile=dict(display_name='Alex')))
    if 'user=UBOT' in args: emit(user=dict(id='UBOT',is_bot=True,name='bot'))
    assert 'user=UNEW' in args
    emit(user=dict(id='UNEW',profile=dict(real_name='Morgan')))
if method=='users.conversations':
    assert args[args.index('--method')+1]=='GET' and 'limit=200' in args and 'exclude_archived=true' in args
    if 'cursor=next' in args:
        emit(channels=[dict(id='CCHANNEL',name='test',is_member=True),dict(id='GMPIM',is_mpim=True)])
    emit(channels=[dict(id='DDM',is_im=True,user='UPEER')],response_metadata=dict(next_cursor='next'))
if method in ('conversations.history','conversations.replies'):
    assert args[args.index('--method')+1]=='GET' and '--json' not in args
    query=dict(arg.split('=',1) for arg in args if '=' in arg)
    assert query['limit'] in ('200','50') and query['inclusive']=='true' and query['channel']
    assert float(query['latest'])>0 and ('oldest' not in query or float(query['oldest'])>0)
    if method=='conversations.replies':
        assert float(query['ts'])>0
if method=='conversations.history':
    # Two months ago, newest first, for a request that ends at the first message below.
    if 'channel=DDM' in args and (root/'slack-old').exists() and float(query['latest'])<int((root/'event-base').read_text())/1000+1:
        old=[m for m in json.loads((root/'slack-old').read_text()) if float(m['ts'])<=float(query['latest'])]
        emit(messages=old[:200],has_more=len(old)>200)
    msgs=[]
    if 'channel=CCHANNEL' in args and team=='T_A':
        msgs.append(dict(ts='1700000010.000001',bot_id='B42',bot_profile=dict(name='Release desk'),text='Deploy',blocks=[
            dict(type='header',text=dict(type='plain_text',text='Release :rocket:')),
            dict(type='section',text=dict(type='mrkdwn',text='*Ready* <https://example.org/pr|Review> <!here> <@UOWNER> <script>bad</script>')),
            dict(type='actions',elements=[dict(type='button',text=dict(text='Unsafe'),url='javascript:bad',value='target-private')])
        ],attachments=[dict(color='good',title='Change 52',fields=[dict(title='Service',value='Gateway',short=True)])],
          files=[dict(id='F42',name='report.txt',size=6,mimetype='text/plain',url_private_download='https://files.slack.com/private/42')],
          reactions=[dict(name='rocket',users=['UPEER'],count=1)]))
    if 'channel=DDM' in args:
        msgs=[dict(user='UPEER',text='hello <@UOWNER>',ts='1700000000.000001',reply_count=1)]
        if (root/'events').exists():
            msgs+=[dict(user='USLACKBOT',text='system',ts='1700000002.000001'),dict(bot_id='B12',user='UBOT',text='bot',ts='1700000003.000001'),dict(bot_id='B12',text='bot',ts='1700000004.000001'),dict(user='UPEER',subtype='channel_join',text='join',ts='1700000005.000001')]
        if (root/'slack-in').exists():
            msgs+=json.loads((root/'slack-in').read_text())
    if 'channel=CCHANNEL' in args and (root/'events').exists():
        msgs+=[dict(user='UNEW',text='hello <@UOWNER|me> <@UPEER|other>',ts='1700000006.000001')]
    emit(messages=msgs)
if method=='conversations.replies':
    emit(messages=[dict(user='UOWNER',text='hello',ts='1700000001.123456',thread_ts='1700000000.000001')])
payload=json.loads(args[args.index('--json')+1])
if method=='conversations.open':
    assert payload['users']=='UNEW'
    emit(channel=dict(id='DNEW',user='UNEW'))
if method=='chat.postMessage':
    if payload['text'].startswith('only-'):
        assert payload['text']=='only-'+team
    if (root/'unknown').exists():
        print('HTTP/2 503\n')
        emit(ok=False,error='internal_error')
    if (root/'limited').exists():
        print('HTTP/2 429\nRetry-After: 42\n')
        emit(ok=False,error='ratelimited')
    emit(channel=payload['channel'],ts='1700000999.000001')
assert method in ['chat.delete','reactions.add','reactions.remove']
emit()

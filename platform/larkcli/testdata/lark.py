#!/usr/bin/env python3
import json, sys, os, time
from pathlib import Path

args = sys.argv[1:]
root = Path(os.environ['CC_STAND_FIXTURE'])
def value(k):
    return args[args.index(k)+1] if k in args else ''
def emit(data):
    if (root/'event-base').exists():
        base = int((root/'event-base').read_text())
        body = data.get('data', data) if isinstance(data, dict) else {}
        for msg in body.get('items', []) + body.get('messages', []) if isinstance(body, dict) else []:
            ts = int(msg.get('create_time', 0))
            if 1700000000000 <= ts < 1700000010000:
                msg['create_time'] = str(base + ts - 1700000000000)
    print('Querying... [notice]')
    print(json.dumps(data))
    print('upgrade available')
    sys.exit(0)

safe_args = args.copy()
if '--device-code' in args:
    safe_args[args.index('--device-code') + 1] = '[hidden]'
with (root/'lark.log').open('a') as log:
    print(' '.join(safe_args), file=log)
profile = value('--profile')
config = os.environ.get('LARKSUITE_CLI_CONFIG_DIR','')
with (root/'routes.jsonl').open('a') as log:
    print(json.dumps([profile,config,Path(sys.argv[0]).name,safe_args]),file=log)
for key in ('LARK_CLI_PROFILE', 'LARK_CLI_CONFIG_DIR', 'LARKSUITE_CLI_PROFILE',
            'LARKSUITE_CLI_USER_ACCESS_TOKEN', 'LARKSUITE_CLI_TENANT_ACCESS_TOKEN',
            'LARKSUITE_CLI_APP_ID', 'LARKSUITE_CLI_APP_SECRET', 'LARKSUITE_CLI_UNRELATED'):
    assert key not in os.environ, key
assert os.environ.get('LARKSUITE_CLI_NO_UPDATE_NOTIFIER') == '1'
assert os.environ.get('LARKSUITE_CLI_NO_SKILLS_NOTIFIER') == '1'
if (root/'check-env').exists():
    assert os.environ.get('LARK_CLI_NO_PROXY') == '1' and os.environ.get('NO_PROXY') == '*'
    assert 'LARK_CLI_UNRELATED' not in os.environ
    assert config == (root/'check-env').read_text()
core = ('offline_access im:chat:read im:chat.members:read im:message:readonly '
        'im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user '
        'im:message.send_as_user im:resource contact:user.base:readonly')
oa = ['approval:'+s for s in ['approval:read','instance:read','task:read','task:write']]
def fail(subtype, message, **kw):
    print(json.dumps(dict(ok=False,error=dict(subtype=subtype,message=message,**kw))),file=sys.stderr)
    sys.exit(3)
profiles = [dict(name='test', active=True, user='Owner', tenantName='Studio')]
if (root/'multi').exists():
    profiles += [dict(name='orgB',tenantName='Factory',user='Owner B'),dict(name='orgA',user='Owner A',tenantName='Lab')]
if (root/'profiles.json').exists():
    profiles=json.loads((root/'profiles.json').read_text())
for p in profiles:
    p.setdefault('appId','cli_'+p['name'])
import hashlib
sandbox = root / hashlib.sha256(config.encode()).hexdigest()
sandbox.mkdir(exist_ok=True)
created = sandbox / 'apps.json'
apps = json.loads(created.read_text()) if created.exists() else []
# A named init updates the exact entry, including an unfinished profile.
profiles = [p for p in profiles if not any(a['name']==p['name'] for a in apps)] + apps
if args[:2] == ['profile','list']:
    print(json.dumps(profiles))
    sys.exit(0)
if args[:2] == ['config','init']:
    name = value('--name')
    assert name and value('--brand') in ('feishu','lark')
    if '--new' in args:
        print('  https://accounts.feishu.cn/registration?user_code=register',file=sys.stderr,flush=True)
        while (root/'wait-register').exists(): time.sleep(.05)
        app='cli_registered'
    else:
        assert '--app-secret-stdin' in args and sys.stdin.read().strip() == 'fixture-secret'
        app=value('--app-id')
        assert app.startswith('cli_')
    apps = [a for a in apps if a['name'] != name]
    apps.append(dict(name=name,appId=app,brand=value('--brand')))
    created.write_text(json.dumps(apps))
    print(json.dumps(dict(appId=app,appSecret='****',brand=value('--brand'))))
    sys.exit(0)
entry = next((p for p in profiles if p['name']==profile),None)
if not entry: fail('not_configured',f'profile "{profile}" not found')
grants = sandbox / (hashlib.sha256(profile.encode()).hexdigest()+'.grant')
if args[:2] == ['auth','login']:
    assert '--json' in args
    if (root/'login-error').exists():
        fail('missing_scope','Missing im:chat:read private-secret',console_url='https://open.feishu.cn/app/fixture')
    if '--no-wait' in args:
        scopes=value('--scope').split()
        if '--domain' in args:
            scopes += [s for s in core.split() if s!='im:message.send_as_user']
        assert scopes
        grants.with_suffix('.requested').write_text(' '.join(scopes))
        print(json.dumps(dict(verification_url='https://accounts.feishu.cn/device?user_code=fixture',
                            device_code='fixture-device',expires_in=240)))
        sys.exit(0)
    assert value('--device-code')=='fixture-device'
    while (root/'wait-login').exists(): time.sleep(.05)
    requested=grants.with_suffix('.requested').read_text().split()
    missing=[s for s in requested if (s.startswith('approval:') and (root/'no-oa').exists()) or
             (s=='im:message:readonly' and (root/'no-read').exists())]
    granted=[s for s in requested if s not in missing]
    grants.write_text(' '.join(granted))
    result=dict(event='authorization_complete',user_open_id='ou_self',scope=' '.join(granted),
                requested=requested,granted=granted,missing=missing)
    if missing: result['warning']=dict(type='missing_scope')
    print(json.dumps(result))
    sys.exit(3 if missing else 0)
if args[:3]==['api','GET','/open-apis/tenant/v2/tenant/query']:
    emit(dict(code=99991672))
if args[:2] == ['auth','status']:
    available = (grants.exists() or (entry not in apps and not (root/'signed-out').exists())) and not (root/'unavailable').exists()
    scope = grants.read_text() if grants.exists() else core + (' ' + ' '.join(oa) if not (root/'no-oa').exists() else '')
    emit(dict(appId=entry['appId'],identities=dict(user=dict(openId='ou_self',available=available,scope=entry.get("scope",scope)))))
if args[:2] == ['auth','scopes']:
    if 'appScopes' in entry:
        if entry['appScopes'] is None: sys.exit(1)
        emit(entry['appScopes'])
    emit(dict(userScopes=[] if (root/'no-oa').exists() else oa))
assert value('--as') == 'user'
params=json.loads(value('--params') or '{}')
if (root/'world.json').exists() and (args[1] in ('+chat-list','+threads-messages-list') or args[0]=='api' and args[2].endswith('/im/v1/messages')):
    world=json.loads((root/'world.json').read_text())
    if args[1]=='+chat-list':
        chats=sorted(world['chats'],key=lambda c:-c['active']) if value('--sort')=='active_time' else world['chats']
        emit(dict(chats=[dict(chat_id=c['id'],chat_mode='group',name=c['id']) for c in chats]))
    thread=value('--thread') or (params['container_id'] if params.get('container_id_type')=='thread' else '')
    rows=[m for m in world['messages'] if (m.get('thread_id')==thread if thread else m['chat_id']==params['container_id'] and not m.get('root_id'))]
    rows=[m for m in rows if int(params.get('start_time',0))*1000<=int(m['create_time'])<=int(params.get('end_time',1<<40))*1000]
    rows.sort(key=lambda m:int(m['create_time']),reverse=params.get('sort_type')=='ByCreateTimeDesc')
    at=int(params.get('page_token') or value('--page-token') or 0)
    emit(dict(items=rows[at:at+50],has_more=len(rows)>at+50,page_token=str(at+50)))
if args[1] == '+get-user':
    emit(dict(user=dict(open_id='ou_self',avatar=dict(avatar_240='https://example.org/self'))))
if args[1] == '+chat-list':
    if (root/'ranks.json').exists():
        assert value('--sort') == 'active_time'
        emit(dict(chats=[dict(chat_id=c,chat_mode='p2p',name=c,p2p_target_type='user',p2p_target_id='ou_'+c) for c in json.loads((root/'ranks.json').read_text())]))
    if profile=='orgB':
        emit(dict(chats=[dict(chat_id='oc_dm',chat_mode='p2p',name='Report assistant',p2p_target_id='ou_peer',p2p_target_type='bot')]))
    if value('--page-token'):
        emit(dict(chats=[dict(chat_id='oc_group',chat_mode='group',name='Project')]))
    emit(dict(chats=[dict(chat_id='oc_dm',chat_mode='p2p',name='Alex',p2p_target_id='ou_peer')],has_more=True,page_token='next'))
if args[1]=='+chat-members-list':
    emit(dict(users=[dict(member_id='ou_new',name='Taylor',avatar_url='https://example.org/taylor')], bots=[dict(app_id='cli_app',name='Metrics')]))
if args[:3] in (['im','images','create'], ['im','files','create']):
    field, _, path = value('--file').partition('=')
    data = json.loads(value('--data'))
    assert field == args[1][:-1] and path == './'+Path(path).name and Path(path).stat().st_size
    if (root/'upload-output').exists():
        output = (root/'upload-output').read_bytes()
        failed = b'"ok":false' in output
        (sys.stderr if failed else sys.stdout).buffer.write(output)
        sys.exit(3 if failed else 0)
    if (root/'upload-code').exists():
        emit(dict(code=int((root/'upload-code').read_text()),msg='refused'))
    while (root/'wait-upload').exists(): time.sleep(.05)
    kind = data['image_type'] if field=='image' else data['file_type']
    with (root/'uploads.jsonl').open('a') as log:
        print(json.dumps(dict(data,name=Path(path).name,size=Path(path).stat().st_size)),file=log)
    (root/'uploaded').write_bytes(Path(path).read_bytes())
    emit(dict(ok=True,identity='user',data={'image_key':'img_up'} if field=='image' else {'file_key':'file_'+kind}))
if args[0]=='api' and args[1]=='POST':
    assert args[2].endswith('/chat_p2p/batch_query') and json.loads(value('--data'))['chatter_ids']==['ou_new']
    emit(dict(p2p_chats=[]))
if args[:3]==['api','GET','/open-apis/im/v1/messages/om_parent']:
    if (root/'list-only').exists(): sys.exit(1)
    emit(dict(items=[dict(message_id='om_parent',chat_id='oc_group',thread_id='omt_thread',create_time='1699000000000',content='older root')]))
if args[0] == 'api':
    if (root/'ranks.json').exists():
        chat = params['container_id']
        if (root/chat).exists():
            assert int(params['start_time']) > time.time()-60
            emit(dict(items=[dict(chat_id=chat,message_id='om_wake',msg_type='text',sender=dict(id='ou_'+chat),create_time=(root/chat).read_text(),body=dict(content=json.dumps(dict(text='fixture'))))]))
        emit(dict(items=[]))
    if (root/'cold-pages').exists():
        assert params['sort_type']=='ByCreateTimeDesc'
        page=int(params.get('page_token','0'))
        assert page<4
        rows=[dict(message_id='om_'+str(i),sender=dict(id='ou_peer'),create_time=str(1700000000000-i),content='fixture') for i in range(page*50,page*50+50)]
        if page==0: rows[0]['thread_id']='omt_thread'
        emit(dict(items=rows,has_more=True,page_token=str(page+1)))
    assert 'with_sender_name' not in params
    items=[]
    if params['container_id_type']=='thread':
        if params['container_id']=='om_parent' and (root/'deny-root').exists(): sys.exit(1)
        assert params['container_id'] in ('omt_thread','om_parent')
        emit(dict(items=[dict(message_id='om_card', thread_id='omt_thread',
                              sender=dict(id='cli_app', sender_type='app'), msg_type='interactive',
                              create_time='1700000000123', body=dict(content=dict(title='Thread card')))]))
    if params['container_id']=='oc_group' and (root/'events').exists():
        items=[dict(message_id='om_group',msg_type='text',sender=dict(id='ou_new'),content='<at user_id="ou_mention">Pat</at>',create_time='1700000000001',mentions=[dict(id='ou_mention',name='Pat')])]
    if params['container_id']=='oc_dm':
        items=[dict(message_id='om_root',thread_id='omt_thread',msg_type='text',sender=dict(id='ou_peer', name='Alex'),
            body=dict(content=json.dumps(dict(text='hello @user'))), create_time='1700000000123', mentions=[dict(id='ou_self',key='@user')])]
        if profile=='orgB':
            card = dict(title='Weekly review', elements=[
                [dict(tag='text', text='Revenue <script>alert(1)</script>'),
                 dict(tag='a', href='javascript:alert(1)', text='unsafe')],
                [dict(tag='button', text='Open report', href='https://example.org/report')]])
            emit(dict(items=[dict(message_id='om_root', msg_type='interactive',
                                  sender=dict(id='cli_app', sender_type='app'), create_time='1700000000321',
                                  body=dict(content=json.dumps(card)))]))
        if (root/'thread-phase').exists():
            phase=(root/'thread-phase').read_text()
            ts=int(time.time())-3600
            if phase=='3' or int(params.get('start_time',0))>ts:
                emit(dict(items=[]))
            items[0]['create_time']=str(ts*1000)
            if phase=='1':
                del items[0]['thread_id']
            emit(dict(items=items))
        if (root/'events').exists():
            items.extend([dict(message_id='om_system',msg_type='system',sender=dict(id='system',sender_type='system'),content='notice',create_time='1700000003123'),dict(message_id='om_bot',sender=dict(id='cli_app',id_type='app_id',sender_type='app'),content='bot',create_time='1700000004123')])
        if (root/'media').exists():
            items.append(dict(message_id='om_image',msg_type='image',sender=dict(id='ou_peer'),create_time='1700000002122',body=dict(content=json.dumps(dict(image_key='v2_test')))))
            items.append(dict(message_id='om_media',msg_type='file',sender=dict(id='ou_peer'),create_time='1700000002123',body=dict(content=json.dumps(dict(file_key='file_test',file_name='test.txt')))))
        if (root/'lark-in').exists():
            items+=json.loads((root/'lark-in').read_text())
    emit(dict(code=0,data=dict(items=items)))
if args[1] == '+threads-messages-list':
    if (root/'cold-pages').exists():
        assert value('--thread')=='omt_thread'
        page=int(value('--page-token') or 0)
        assert page<=1
        rows=[dict(message_id='om_reply'+str(i),sender=dict(id='ou_peer'),create_time=str(1700000001000+i),content='reply') for i in range(page*50,page*50+50)]
        emit(dict(messages=rows,has_more=page==0,page_token='1' if page==0 else ''))
    if (root/'no-reactions-scope').exists():
        emit(dict(ok=False,error=dict(type='permission')))
    if (root/'thread-phase').exists():
        phase=(root/'thread-phase').read_text()
        assert value('--thread')=='omt_thread'
        emit(dict(messages=[dict(message_id='om_phase'+phase,sender=dict(id='ou_peer'),create_time=str(int(time.time()*1000)-1100),content='reply')]))
    if (root/'partial').exists():
        emit(dict(messages=[],has_more=True,page_token='repeated'))
    emit(dict(messages=[dict(message_id='om_child',thread_id='omt_thread',sender=dict(id='ou_peer'),create_time='1700000001123',content='child',mentions=[dict(id=dict(open_id='ou_self'))])]))
if args[1]=='+messages-resources-download':
    if value('--file-key')=='v2_test':
        assert value('--type')=='image'
    blob = root/('blob-'+value('--file-key'))
    Path(value('--output')).write_bytes(blob.read_bytes() if blob.exists() else b"fixture")
    emit(dict(ok=True))
if args[1] in ['+messages-send','+messages-reply']:
    assert '--image' not in args and '--file' not in args
    if (root/'send-output').exists():
        output = (root/'send-output').read_bytes()
        failed = b'"ok":false' in output
        (sys.stderr if failed else sys.stdout).buffer.write(output)
        sys.exit(3 if failed else 0)
    if '--user-id' in args:
        assert value('--user-id')=='ou_new'
        emit(dict(ok=True,data=dict(message_id='om_first',chat_id='oc_new')))
    if value('--msg-type') in ('file','image','media'):
        # Lark refuses a message whose type does not match the upload (230055).
        content = json.loads(value('--content'))
        expect = dict(file={'file_key'},image={'image_key'},media={'file_key','image_key'})[value('--msg-type')]
        assert set(content) == expect and 0 < len(value('--idempotency-key')) <= 50
        if (content.get('file_key')=='file_mp4') != (value('--msg-type')=='media'):
            emit(dict(ok=False,error=dict(type='api',code=230055)))
        if (root/'reject').exists():
            emit(dict(ok=False,error=dict(type='auth')))
        emit(dict(ok=True,data=dict(message_id='om_file',chat_id='oc_dm')))
    assert 0 < len(value('--idempotency-key')) <= 50
    if (root/'reject').exists():
        emit(dict(ok=False,error=dict(type='auth')))
    if (root/'unknown').exists():
        sys.exit(1)
    emit(dict(ok=True,data=dict(message_id='om_sent',chat_id='oc_dm')))
if args[1:3]==['reactions','list']:
    last='page_token' in params
    emit(dict(items=[dict(reaction_id='mine' if last else 'theirs',operator=dict(operator_id='ou_self' if last else 'ou_other'),reaction_type=dict(emoji_type='THUMBSUP'))],has_more=not last,page_token='two'))
if args[1:3]==['tasks','query']:
    rows=[] if (root/'gone').exists() else [10,3000,5000]
    emit(dict(tasks=[dict(task_id='task'+str(i),instance_code=str(i),initiator_name='Alex',support_api_operate=not (root/'readonly').exists(),status={10:'Todo',3000:'1',5000:1}[i]) for i in rows]))
if args[1:3]==['instances','get']:
    code=params['instance_code']
    form=[dict(name='事由',value='出租车'),dict(name='金额',value=code+' CNY')]
    if (root/'complex').exists() and code=='10':
        form=form[:1]+[dict(name='明细',type='fieldList',value=[[dict(value='8000 CNY')]]),dict(name='报销总额',type='formula',value='8200 CNY'),dict(name='补贴金额',type='amount',value='200 CNY')]
    state='PENDING' if not (root/'gone').exists() else {'10':'APPROVED','3000':'TRANSFERRED','5000':'REJECTED'}[code]
    owner='ou_other' if (root/'reassigned').exists() else 'ou_self'
    emit(dict(status='PENDING',definition_name='报销',user_id='ou_peer',tasks=[dict(id='task'+code,user_id=owner,status=state)],form=json.dumps(form)))
if args[1]=='reactions':
    if args[2]=='delete':
        assert params['reaction_id']=='mine'
elif args[1] in ('messages','tasks'):
    assert '--yes' in args
else:
    raise AssertionError()
emit(dict(ok=True,data={}))

const usd=new Intl.NumberFormat('en-US',{style:'currency',currency:'USD',minimumFractionDigits:2,maximumFractionDigits:6});
function money(amount){return amount!==0&&Math.abs(amount)<0.000001?(amount<0?'−':'')+'< $0.000001':usd.format(amount)}

function currentPeriodScope(key,usage){
  const period=usage.key_periods?.[key];if(!period)throw Error('找不到该 Key 的统计周期');
  const params=new URLSearchParams({key_id:key,snapshot:usage.ledger_snapshot,until_ms:Date.parse(period.next_reset_at)});
  const manual=Date.parse(period.manual_reset_at),legacyWarning=period.ledger_floor==null&&manual>0;
  params.set('from_ms',Math.max(Date.parse(period.period_start),legacyWarning?manual:0));if(period.ledger_floor!=null)params.set('after_id',period.ledger_floor);
  return {params,legacyWarning};
}

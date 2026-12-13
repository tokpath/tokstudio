// Keep the invite and brand supplied by the server. The activity is only
// a suggestion; the order service determines eligibility and final terms.
export function activityShareURL(inviteURL:string,campaignID:string) {
 try {
  const u=new URL(inviteURL);
  if(!campaignID || !["https:","http:"].includes(u.protocol) || !u.searchParams.get("invite") && !u.searchParams.get("invite_code"))return;
  u.pathname="/login";
  u.searchParams.set("next","/workspace/buy?"+new URLSearchParams({campaign_id:campaignID}));
  u.hash="";
  return u.toString();
 }catch{return;}
}

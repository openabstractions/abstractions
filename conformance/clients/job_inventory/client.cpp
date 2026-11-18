#include <abstraction/facade/client.hpp>
#include <iostream>
#include <map>
#include <set>
using namespace abstraction;
void require(bool b) { if (!b) throw std::runtime_error("inventory assertion failed"); }
template<class F> void refuses(F f) { bool caught=false; try {f();} catch (...) {caught=true;} require(caught); }
int main(int argc,char** argv) {
 try {
  if(argc!=3) { std::cout << "job_inventory_consumer ENDPOINT pages|denied\n"; return argc==2?0:2; }
  facade::ResolutionClient resolver(argv[1]);
  auto inventory=facade::resolve_job_inventory(resolver);
  auto generic=facade::resolve_service<job::acceptance::JobInventoryService>(resolver);
  if(std::string(argv[2])=="denied") { require(generic->list_work("",2).outcome=="forbidden"); return 0; }
  auto acceptance=facade::resolve_service<job::acceptance::RecoverableAcceptanceService>(resolver);
  auto operations=facade::resolve_service<job::acceptance::OperationControlService>(resolver);
  auto history=acceptance->get_history_window();
  std::set<std::string> submitted,seen;
  // Even submissions carry a caller label and odd ones none; ListWork reports each (JOB-A12).
  std::map<std::string,std::string> labels;
  for(int i=0;i<5;i++) {
   job::acceptance::Submission s; s.identity.key=std::to_string(i); s.identity.history_epoch=history.history_epoch;
   s.kind="download"; s.spec={'{','}'}; if(i%2==0) s.label="cpp fixture \xc2\xb7 "+std::to_string(i);
   auto r=acceptance->submit(s);require(r.outcome=="accepted");submitted.insert(r.receipt->operation_id);labels[r.receipt->operation_id]=s.label;
   require(acceptance->reconcile(s.identity).receipt->operation_id==r.receipt->operation_id);
   require(operations->observe_work(s.identity).outcome=="observed");
   auto followed=operations->follow_work(s.identity,"",0);
   require(followed.outcome=="changed" && followed.snapshot && !followed.next.empty());
   require(followed.snapshot->receipt.operation_id==r.receipt->operation_id);
   if(i==0) {
    auto unchanged=operations->follow_work(s.identity,followed.next,0);
    require(unchanged.outcome=="unchanged" && unchanged.next==followed.next && !unchanged.snapshot);
   }
  }
  auto first=generic->list_work("",2);require(first.outcome=="page" && !first.complete);
  auto labelled=[&](const job::acceptance::OperationSnapshot& s){require(s.label==labels.at(s.receipt.operation_id) && !s.label_derived);};
  for(const auto& s:first.snapshots) {labelled(s);seen.insert(s.receipt.operation_id);}
  auto second=generic->list_work(first.next,2);auto replay=generic->list_work(first.next,2);
  require(second.next==replay.next && second.snapshots.size()==replay.snapshots.size());
  for(std::size_t i=0;i<second.snapshots.size();i++) require(second.snapshots[i].receipt.operation_id==replay.snapshots[i].receipt.operation_id);
  auto page=second;
  for(int count=0;;count++) {
   require(count<20 && page.outcome=="page");
   for(const auto& s:page.snapshots) {labelled(s);require(seen.insert(s.receipt.operation_id).second);}
   if(page.complete) break;
   page=generic->list_work(page.next,2);
  }
  require(seen==submitted);require(generic->list_work(first.next,2).outcome=="gap");
  // The service answers a limit outside 1..64 as invalid.
  require(inventory->list_work("",0).outcome=="invalid");require(inventory->list_work("",65).outcome=="invalid");
  ipc::CancellationSource source;source.cancel();
  refuses([&]{facade::resolve_job_inventory(resolver.with_cancellation(source.token()))->list_work("",2);});
  refuses([&]{facade::resolve_job_inventory(resolver,{},facade::Scope::Any,ipc::Clock::now())->list_work("",2);});
  require(inventory->list_work("",2).outcome=="page");
  std::cout << "pages continuation replay gap labels cancellation deadline invalid-limits passed\n";
  return 0;
 } catch(const std::exception& e) {std::cerr<<e.what()<<'\n';return 1;}
}

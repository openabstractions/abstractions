package main

import (
	"fmt"
	"strings"
)

// cppListCommon is the list helpers' shared code in a C++ header. A
// detail::ListItems gives what fill takes from each page, the items or the
// page itself. It is a range: next() gives the next item or nothing at the
// end. A next() that throws ListRestart leaves it usable, and the next call
// reads the list again from its first item.
const cppListCommon = `// ListRestart is a list helper's report of a gap after it gave items: the next
// step reads the list again from its first item. Drop what this reading gave.
struct ListRestart:std::runtime_error{std::string service,method;ListRestart(std::string s,std::string m):std::runtime_error(s+" "+m+": the list restarts after a gap"),service(std::move(s)),method(std::move(m)){}};
// ListRefusal ends a list helper when a page answers outcome, which is neither
// the list's page word nor gap, or "stalled": a page whose next cursor is the
// one just asked for, or a gap directly after a restart. page is that page
// record.
template<class Page>struct ListRefusal:std::runtime_error{std::string service,method,outcome;Page page;ListRefusal(std::string s,std::string m,std::string o,Page p):std::runtime_error(s+" "+m+": list refused: "+o),service(std::move(s)),method(std::move(m)),outcome(std::move(o)),page(std::move(p)){}};
namespace detail {
template<class Page,class Item,class Read>class ListItems{
Read read_;const char* service_;const char* method_;std::vector<std::string> pages_;void(*fill_)(std::vector<Item>&,Page&);std::string Page::*next_;bool Page::*end_;const char* gap_;bool follow_;
std::string cursor_;bool held_=false,last_=false,done_=false,restarted_=false;std::optional<Page> stalled_;std::vector<Item> buffer_;std::size_t at_=0;
public:
// A follower (follow) reads an observation: pages answers whose outcome is in
// pages from cursor, never ends by itself, keeps a repeated cursor and asks
// again after a call's error.
ListItems(Read read,const char* service,const char* method,std::vector<std::string> pages,void(*fill)(std::vector<Item>&,Page&),std::string Page::*next,bool Page::*end,std::string cursor="",const char* gap="gap",bool follow=false):read_(std::move(read)),service_(service),method_(method),pages_(std::move(pages)),fill_(fill),next_(next),end_(end),gap_(gap),follow_(follow),cursor_(std::move(cursor)){}
// next gives the next item, or nothing at the end of the list. It throws
// ListRestart, ListRefusal<Page> or the call's own error.
std::optional<Item> next(){for(;;){if(at_<buffer_.size()){held_=true;return std::move(buffer_[at_++]);}if(done_||last_){done_=true;return std::nullopt;}if(stalled_){done_=true;throw ListRefusal<Page>(service_,method_,"stalled",std::move(*stalled_));}std::optional<Page> page;try{page.emplace(read_(cursor_));}catch(...){done_=!follow_;throw;}std::string word(wire_name(page->outcome));if(gap_&&word==gap_){if(restarted_){done_=true;throw ListRefusal<Page>(service_,method_,"stalled",std::move(*page));}restarted_=true;cursor_.clear();if(held_){held_=false;throw ListRestart(service_,method_);}continue;}bool known=false;for(const auto& w:pages_)known=known||w==word;if(!known){done_=true;throw ListRefusal<Page>(service_,method_,word,std::move(*page));}std::string asked=std::move(cursor_);cursor_=(*page).*next_;restarted_=false;last_=!follow_&&(cursor_.empty()||(end_&&(*page).*end_));if(!follow_&&!last_&&cursor_==asked)stalled_=*page;fill_(buffer_,*page);at_=0;}}
// close stops the list; the next call ends it.
void close(){done_=true;}
struct End{};
struct Iterator{ListItems* list;std::optional<Item> value;Iterator& operator++(){value=list->next();return *this;}void close(){list->close();value.reset();}const Item& operator*()const{return *value;}bool operator!=(End)const{return value.has_value();}};
Iterator begin(){Iterator it{this,std::nullopt};++it;return it;}
End end(){return {};}
};
template<class Item,class Items>std::vector<Item> list_all(Items items){std::vector<Item> out;for(;;){try{while(auto item=items.next())out.push_back(std::move(*item));return out;}catch(const ListRestart&){out.clear();}}}
}  // namespace detail
`

func cppListTypes(b *strings.Builder, s *Definition) {
	if hasList(s) {
		b.WriteString(cppListCommon)
	}
}

func cppList(b *strings.Builder, s *Definition, svc Service) {
	for _, m := range svc.Methods {
		if m.List == "" {
			continue
		}
		shape, err := listFields(s, m)
		if err != nil {
			panic(err) // Parsing validated every list method.
		}
		cursor, read := observeLocal(m, "cpp", "list_cursor"), observeLocal(m, "cpp", "list_read")
		var captures, call, names []string
		for _, f := range m.Args {
			if f.Name == m.List {
				call = append(call, cursor)
				continue
			}
			captures = append(captures, cppParam(f))
			call = append(call, cppParam(f))
			names = append(names, cppParam(f))
		}
		pageT := cppReturn(s, m)
		end := "nullptr"
		if shape.end != nil {
			end = "&" + pageT + "::" + shape.end.Ident("cpp")
		}
		helpers := listHelperNames(m)[1]
		lambda := fmt.Sprintf("auto %s=[%s](const std::string& %s){return this->%s(%s);};", read, strings.Join(append([]string{"this"}, captures...), ","), cursor, cppMethod(m), strings.Join(call, ","))
		b.WriteString(commentLines("// ", listPagesDoc(m, helpers[2])))
		fmt.Fprintf(b, "auto %s(%s){%sreturn detail::ListItems<%s,%s,decltype(%s)>(%s,%q,%q,{%q},[](std::vector<%s>& out,%s& page){out.clear();out.push_back(std::move(page));},&%s::%s,%s);}\n", helpers[2], cppArgs(s, listRest(m)), lambda, pageT, pageT, read, read, svc.WireName, m.Name, shape.page, pageT, pageT, pageT, shape.next.Ident("cpp"), end)
		if shape.items.Name == "" {
			continue
		}
		itemT := cppType(s, Field{Type: listElement(shape.items.Type), Omit: "never"})
		b.WriteString(commentLines("// ", listDoc(m, helpers[0])))
		fmt.Fprintf(b, "auto %s(%s){%sreturn detail::ListItems<%s,%s,decltype(%s)>(%s,%q,%q,{%q},[](std::vector<%s>& out,%s& page){out=std::move(page.%s);},&%s::%s,%s);}\n", helpers[0], cppArgs(s, listRest(m)), lambda, pageT, itemT, read, read, svc.WireName, m.Name, shape.page, itemT, pageT, shape.items.Ident("cpp"), pageT, shape.next.Ident("cpp"), end)
		b.WriteString(commentLines("// ", listAllDoc(m, helpers[1])))
		fmt.Fprintf(b, "std::vector<%s> %s(%s){return detail::list_all<%s>(%s(%s));}\n", itemT, helpers[1], cppArgs(s, listRest(m)), itemT, helpers[0], strings.Join(names, ","))
	}
}
